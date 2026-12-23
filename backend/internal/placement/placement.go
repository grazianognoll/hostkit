package placement

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const heartbeatWindow = 2 * time.Minute

var (
	ErrNoCapacity      = errors.New("no compatible node has enough remaining capacity")
	ErrPinnedRejected  = errors.New("pinned node is not eligible for a new placement")
	ErrNodeQuarantined = errors.New("target node is quarantined")
	ErrStaleGeneration = errors.New("job placement generation is stale; requeue after confirming the tenant placement")
)

type Request struct {
	CPUMillicores int64
	RAMMB         int64
	DiskMB        int64
	Tenants       int64
	HostMode      string
	Region        string
	Arch          string
	Capabilities  []string
	PinnedNodeID  *int64
}

type Decision struct {
	NodeID     *int64
	Local      bool
	Generation int64
	Pinned     bool
}

func HeadroomPercent() int64 {
	raw := strings.TrimSpace(os.Getenv("HOSTKIT_NODE_HEADROOM_PCT"))
	if raw == "" {
		return 10
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 || n > 90 {
		return 10
	}
	return n
}

func NodeJobBudget() int {
	raw := strings.TrimSpace(os.Getenv("HOSTKIT_NODE_JOB_CONCURRENCY"))
	if raw == "" {
		return 4
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 4
	}
	return n
}

func usable(capacity int64) int64 {
	if capacity <= 0 {
		return 0
	}
	remain := capacity * (100 - HeadroomPercent()) / 100
	if remain < 1 {
		return 1
	}
	return remain
}

func fits(node repository.Agent, req Request) bool {
	need := func(capacity, reserved, want int64) bool {
		if want <= 0 || capacity <= 0 {
			return true
		}
		return reserved+want <= usable(capacity)
	}
	return need(node.CapacityCPUMillicores, node.ReservedCPUMillicores, req.CPUMillicores) &&
		need(node.CapacityRAMMB, node.ReservedRAMMB, req.RAMMB) &&
		need(node.CapacityDiskMB, node.ReservedDiskMB, req.DiskMB) &&
		need(node.CapacityMaxTenants, node.ReservedTenants, req.Tenants)
}

func capabilitiesContain(raw string, required []string) bool {
	if len(required) == 0 {
		return true
	}
	var list []string
	if json.Unmarshal([]byte(raw), &list) != nil {
		var mapped map[string]any
		if json.Unmarshal([]byte(raw), &mapped) != nil {
			return false
		}
		for key := range mapped {
			list = append(list, key)
		}
	}
	have := map[string]bool{}
	for _, item := range list {
		have[strings.ToLower(item)] = true
	}
	for _, need := range required {
		if !have[strings.ToLower(need)] {
			return false
		}
	}
	return true
}

func compatible(node repository.Agent, req Request, now time.Time) bool {
	if node.State != "enabled" {
		return false
	}
	if !repository.HeartbeatFresh(node.LastSeenAt, now, heartbeatWindow) && node.LastSeenAt != nil {
		return false
	}
	// Newly registered nodes without a heartbeat remain eligible so operators can
	// enroll capacity before the first successful ping.
	if req.HostMode != "" && node.HostMode != "" && node.HostMode != req.HostMode {
		return false
	}
	if req.Region != "" && node.Region != "" && node.Region != req.Region {
		return false
	}
	if req.Arch != "" && node.Arch != "" && node.Arch != req.Arch {
		return false
	}
	return capabilitiesContain(node.CapabilitiesJSON, req.Capabilities) && fits(node, req)
}

func availableRatio(node repository.Agent) float64 {
	score := func(capacity, reserved int64) float64 {
		if capacity <= 0 {
			return 1
		}
		left := float64(usable(capacity) - reserved)
		if left < 0 {
			left = 0
		}
		return left / float64(capacity)
	}
	return score(node.CapacityCPUMillicores, node.ReservedCPUMillicores) +
		score(node.CapacityRAMMB, node.ReservedRAMMB) +
		score(node.CapacityDiskMB, node.ReservedDiskMB) +
		score(node.CapacityMaxTenants, node.ReservedTenants)
}

func Rank(nodes []repository.Agent, req Request, now time.Time) []repository.Agent {
	var matched []repository.Agent
	for _, node := range nodes {
		if compatible(node, req, now) {
			matched = append(matched, node)
		}
	}
	sort.SliceStable(matched, func(i, j int) bool {
		left, right := availableRatio(matched[i]), availableRatio(matched[j])
		if left == right {
			return matched[i].ID < matched[j].ID
		}
		return left > right
	})
	return matched
}

func registeredNodes(ctx context.Context, store repository.Store) ([]repository.Agent, error) {
	nodes, err := store.Agents().List(ctx)
	if err != nil {
		return nil, err
	}
	return nodes, nil
}

func requestFromPlan(ctx context.Context, store repository.Store, tenantID int64, pinned *int64) Request {
	req := Request{Tenants: 1, PinnedNodeID: pinned, HostMode: os.Getenv("HOSTKIT_HOST_MODE")}
	plan, err := store.Plans().ForTenant(ctx, tenantID)
	if err != nil {
		limits := repository.DefaultLimits()
		req.CPUMillicores = limits["max_cpu_cores"] * 1000
		req.RAMMB = limits["max_memory_mb"]
		req.DiskMB = limits["max_disk_mb"]
		return req
	}
	req.CPUMillicores = plan.Effective["max_cpu_cores"] * 1000
	req.RAMMB = plan.Effective["max_memory_mb"]
	req.DiskMB = plan.Effective["max_disk_mb"]
	return req
}

// PlaceTenant reserves capacity and writes tenant_placements in the current transaction.
func PlaceTenant(ctx context.Context, store repository.Store, tenantID int64, pinned *int64) (repository.TenantPlacement, error) {
	nodes, err := registeredNodes(ctx, store)
	if err != nil {
		return repository.TenantPlacement{}, err
	}
	req := requestFromPlan(ctx, store, tenantID, pinned)
	placement := repository.TenantPlacement{TenantID: tenantID, Generation: 1, State: "active", Pinned: pinned != nil}
	if len(nodes) == 0 {
		return store.Placements().Upsert(ctx, placement)
	}
	now := time.Now()
	var chosen repository.Agent
	if pinned != nil {
		node, err := store.Agents().LockByID(ctx, *pinned)
		if err != nil {
			return repository.TenantPlacement{}, ErrPinnedRejected
		}
		if !compatible(node, req, now) {
			return repository.TenantPlacement{}, ErrPinnedRejected
		}
		chosen = node
	} else {
		ranked := Rank(nodes, req, now)
		if len(ranked) == 0 {
			return repository.TenantPlacement{}, ErrNoCapacity
		}
		chosen, err = store.Agents().LockByID(ctx, ranked[0].ID)
		if err != nil {
			return repository.TenantPlacement{}, err
		}
		if !compatible(chosen, req, now) {
			return repository.TenantPlacement{}, ErrNoCapacity
		}
	}
	ok, err := store.Agents().ReserveCapacity(ctx, chosen.ID, req.CPUMillicores, req.RAMMB, req.DiskMB, req.Tenants)
	if err != nil {
		return repository.TenantPlacement{}, err
	}
	if !ok {
		return repository.TenantPlacement{}, ErrNoCapacity
	}
	id := chosen.ID
	placement.WebNodeID, placement.DBNodeID, placement.MailNodeID = &id, &id, &id
	return store.Placements().Upsert(ctx, placement)
}

func ReassignTenant(ctx context.Context, store repository.Store, tenantID int64, pinned *int64) error {
	current, err := store.Placements().ByTenantID(ctx, tenantID)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = PlaceTenant(ctx, store, tenantID, pinned)
		return err
	}
	if err != nil {
		return err
	}
	if err := ReleaseTenant(ctx, store, tenantID); err != nil {
		return err
	}
	placed, err := PlaceTenant(ctx, store, tenantID, pinned)
	if err != nil {
		return err
	}
	placed.Generation = current.Generation + 1
	_, err = store.Placements().Upsert(ctx, placed)
	return err
}

func ReleaseTenant(ctx context.Context, store repository.Store, tenantID int64) error {
	placement, err := store.Placements().ByTenantID(ctx, tenantID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	req := requestFromPlan(ctx, store, tenantID, nil)
	seen := map[int64]bool{}
	for _, id := range []*int64{placement.WebNodeID, placement.DBNodeID, placement.MailNodeID} {
		if id == nil || seen[*id] {
			continue
		}
		seen[*id] = true
		if err := store.Agents().ReleaseCapacity(ctx, *id, req.CPUMillicores, req.RAMMB, req.DiskMB, req.Tenants); err != nil {
			return err
		}
	}
	return store.Placements().DeleteByTenantID(ctx, tenantID)
}

func FenceJob(ctx context.Context, store repository.Store, job repository.Job) error {
	if job.TenantID == nil {
		return nil
	}
	placement, err := store.Placements().ByTenantID(ctx, *job.TenantID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if job.Type != TenantMigrationJob && job.PlacementGeneration != nil && *job.PlacementGeneration != placement.Generation {
		return fmt.Errorf("%w: job generation %d, current generation %d", ErrStaleGeneration, *job.PlacementGeneration, placement.Generation)
	}
	nodeID := job.NodeID
	if nodeID == nil {
		nodeID = placement.WebNodeID
	}
	if nodeID == nil {
		return nil
	}
	node, err := store.Agents().ByID(ctx, *nodeID)
	if err != nil {
		return fmt.Errorf("placed node unavailable")
	}
	if node.State == "quarantined" {
		return ErrNodeQuarantined
	}
	return nil
}
