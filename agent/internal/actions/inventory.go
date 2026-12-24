package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const ActionTenantInventory = "tenant_inventory"

type inventoryContainer struct {
	ID      string
	Project string
	Home    string
	Service string
	Status  string
	Labels  map[string]string
}

type inventoryDomain struct {
	Name      string         `json:"name"`
	ID        int64          `json:"id"`
	Mailboxes []string       `json:"mailboxes"`
	Aliases   map[string]int `json:"aliases"`
}

type tenantInventoryInput struct {
	AccountInput
	Domains           []inventoryDomain `json:"domains"`
	PostgresDatabases []string          `json:"postgres_databases"`
}

// Inventory resource keys are machine names, and values contain only the
// fields needed for comparison. A missing section denotes an unavailable probe.
type inventorySection map[string]string

func (e *Executor) tenantInventory(ctx context.Context, tenant string, raw json.RawMessage) (string, error) {
	var input tenantInventoryInput
	if err := json.Unmarshal(raw, &input); err != nil || input.Tenant != tenant {
		return "", fmt.Errorf("inventory account does not match tenant")
	}
	uid, err := input.uid()
	if err != nil {
		return "", err
	}
	if err := validateInventoryDomains(input.Domains); err != nil {
		return "", err
	}
	for _, database := range input.PostgresDatabases {
		if _, err := postgresIdentifier(database); err != nil || !strings.HasPrefix(database, tenant+"_") || database == tenant+"_" {
			return "", fmt.Errorf("invalid PostgreSQL inventory database")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if err := e.ReattachSiteDatabaseNetworks(ctx, tenant); err != nil {
		return "", err
	}

	sections := make(map[string]inventorySection)
	problems := make(map[string]string)
	probe := func(kind string, fn func() (inventorySection, error)) {
		data, err := fn()
		if err != nil {
			problems[kind] = "probe unavailable"
			return
		}
		if data != nil {
			sections[kind] = data
		}
	}
	home, err := filepath.Abs(filepath.Join(e.clientsRoot, tenant))
	if err != nil {
		return "", err
	}
	accountOK := false
	probe("unix", func() (inventorySection, error) {
		data, err := e.inventoryAccount(ctx, input.AccountInput, home)
		accountOK = err == nil && data["account"] == "present" && data["primary_group"] == "present"
		return data, err
	})

	files, err := e.openTenant(tenant, false)
	switch {
	case errors.Is(err, os.ErrNotExist):
		sections["suspension"] = inventorySection{"services": "active"}
		sections["containers"] = inventorySection{}
		sections["routes"] = inventorySection{}
	case err != nil:
		for _, kind := range []string{"suspension", "containers", "routes", "quota"} {
			problems[kind] = "tenant directory unavailable"
		}
	default:
		defer files.Close()
		scoped := *e
		scoped.files = files
		probe("suspension", func() (inventorySection, error) {
			state, err := readSuspension(files)
			if err != nil {
				return nil, err
			}
			value := "active"
			if state.Blocked {
				value = "suspended"
			}
			if state.JobID > 0 && !state.Complete {
				value = "incomplete"
			}
			return inventorySection{"services": value}, nil
		})
		containers, routes, err := scoped.inventoryContainers(ctx, tenant, false)
		if err != nil {
			problems["containers"] = "probe unavailable"
			problems["routes"] = "probe unavailable"
		} else {
			sections["containers"], sections["routes"] = containers, routes
		}
		if accountOK {
			probe("quota", func() (inventorySection, error) { return scoped.inventoryQuota(ctx, tenant, uid) })
		}
	}
	probe("mysql", func() (inventorySection, error) { return e.inventoryMySQL(ctx, tenant) })
	probe("postgres", func() (inventorySection, error) { return e.inventoryPostgres(ctx, tenant) })
	probe("postgres_schema", func() (inventorySection, error) { return e.inventoryPostgresSchemas(ctx, tenant, sections["postgres"]) })
	probe("postgres_objects", func() (inventorySection, error) {
		return e.inventoryPostgresObjects(ctx, tenant, sections["postgres"], input.PostgresDatabases)
	})
	probe("mail", func() (inventorySection, error) { return e.inventoryMail(ctx, tenant, input.Domains) })
	body, err := json.Marshal(map[string]any{"sections": sections, "errors": problems})
	return string(body), err
}

func (e *Executor) inventoryAccount(ctx context.Context, input AccountInput, home string) (inventorySection, error) {
	data := make(inventorySection)
	for resource, read := range map[string]func() (bool, error){
		"account":       func() (bool, error) { return e.account(ctx, input, home) },
		"primary_group": func() (bool, error) { return e.group(ctx, input) },
	} {
		exists, err := read()
		if err != nil {
			return nil, err
		}
		if exists {
			data[resource] = "present"
		}
	}
	if data["account"] != "present" {
		return data, nil
	}
	output, err := e.host.run(ctx, "", nil, nil, "id", "-Gn", "--", input.Tenant)
	if err != nil {
		return nil, err
	}
	for _, name := range strings.Fields(string(output)) {
		if name == input.Tenant {
			continue
		}
		if len(name) > 64 || strings.ContainsAny(name, "\x00:/") {
			return nil, fmt.Errorf("invalid Unix group")
		}
		data["group:"+name] = "present"
	}
	return data, nil
}

func (e *Executor) inventoryContainers(ctx context.Context, tenant string, strictRoutes bool) (inventorySection, inventorySection, error) {
	home, err := e.trustedTenantPath(tenant)
	if err != nil {
		return nil, nil, err
	}
	ids, err := e.tenantContainers(ctx, tenant)
	if err != nil {
		return nil, nil, err
	}
	containers, routes := make(inventorySection), make(inventorySection)
	const format = `{"ID":{{json .Id}},"Project":{{json (index .Config.Labels "com.docker.compose.project")}},"Home":{{json (index .Config.Labels "com.docker.compose.project.working_dir")}},"Service":{{json (index .Config.Labels "com.docker.compose.service")}},"Status":{{json .State.Status}},"Labels":{{json .Config.Labels}}}`
	for _, id := range ids {
		if !containerIDPattern.MatchString(id) {
			return nil, nil, fmt.Errorf("invalid container ID")
		}
		output, err := e.host.run(ctx, "", nil, nil, "docker", "inspect", "--type", "container", "--format", format, "--", id)
		if err != nil {
			return nil, nil, err
		}
		var row inventoryContainer
		if json.Unmarshal(output, &row) != nil || row.ID != id || row.Project != tenant || row.Home != home || row.Service == "" {
			return nil, nil, fmt.Errorf("container does not belong to the tenant Compose project")
		}
		if previous, ok := containers[row.Service]; ok {
			row.Status = "multiple:" + previous + "," + row.Status
		}
		containers[row.Service] = row.Status
		for key, value := range row.Labels {
			if !strings.HasPrefix(key, "traefik.http.routers.") || !strings.HasSuffix(key, ".rule") {
				continue
			}
			if strictRoutes && (!strings.HasPrefix(key, "traefik.http.routers."+row.Service+"-d") || !strings.HasPrefix(value, "Host(`")) {
				return nil, nil, fmt.Errorf("routing recreation found an unmanaged router")
			}
			// Export hostname presence and section ownership, never arbitrary
			// label values, which can contain credentials.
			for _, part := range strings.Split(value, "Host(`")[1:] {
				host, _, ok := strings.Cut(part, "`)")
				if ok && validateHostname(host) == nil {
					routes[row.Service+":"+host] = "present"
				}
			}
		}
	}
	return containers, routes, nil
}

func (e *Executor) inventoryQuota(ctx context.Context, tenant, uid string) (inventorySection, error) {
	if containerMode() {
		return e.inventoryLoopQuota(ctx, tenant)
	}
	backend, err := configuredQuota()
	if err != nil {
		return nil, err
	}
	q, ok := backend.(linuxQuota)
	if !ok {
		return nil, nil
	}
	home, err := e.trustedTenantPath(tenant)
	if err != nil {
		return nil, err
	}
	relative, err := filepath.Rel(q.mount, home)
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, "../") {
		return nil, fmt.Errorf("tenant is outside configured quota mount")
	}
	mountOutput, err := e.host.run(ctx, "", nil, []string{"LC_ALL=C"}, "findmnt", "-nro", "TARGET,FSTYPE,OPTIONS", "--target", home)
	if err != nil {
		return nil, err
	}
	mount := strings.Fields(string(mountOutput))
	if len(mount) != 3 || mount[0] != q.mount || mount[1] != q.filesystem {
		return nil, fmt.Errorf("configured quota mount mismatch")
	}
	options := strings.Split(mount[2], ",")
	project := slices.Contains(options, "prjquota") || slices.Contains(options, "pquota")
	data := inventorySection{}
	if q.filesystem == "xfs" {
		if !project {
			return nil, fmt.Errorf("project quota is disabled")
		}
		output, err := e.host.run(ctx, "", nil, []string{"LC_ALL=C"}, "xfs_quota", "-x", "-D", os.DevNull, "-P", os.DevNull, "-c", "quota -p -b -N -n -v "+uid, "--", q.mount)
		if err != nil {
			return nil, err
		}
		data["project_kib"], err = parseQuotaHardLimit(output, q.mount)
		return data, err
	}
	modes := map[string]string{"user_kib": "-u"}
	if project {
		modes["project_kib"] = "-P"
	}
	for kind, flag := range modes {
		output, err := e.host.run(ctx, "", nil, []string{"LC_ALL=C"}, "quota", "-v", "-w", "--show-mntpoint", "--hide-device", flag, "--", uid)
		if err != nil {
			return nil, err
		}
		data[kind], err = parseQuotaHardLimit(output, q.mount)
		if err != nil {
			return nil, err
		}
	}
	return data, nil
}

func (e *Executor) inventoryLoopQuota(ctx context.Context, tenant string) (inventorySection, error) {
	if e.loops == nil || e.loops.status != "ok" {
		return nil, nil
	}
	image := filepath.Join(e.loops.root, tenant+".img")
	if _, err := loopImageInfo(image); os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	home := filepath.Join(e.clientsRoot, tenant)
	dev, err := e.loops.mounted(ctx, e.host, home, image)
	if err != nil || dev == "" {
		return nil, fmt.Errorf("tenant loop mount unavailable")
	}
	fsBytes, err := e.loops.filesystemBytes(ctx, e.host, dev)
	if err != nil {
		return nil, err
	}
	kib := strconv.FormatInt(fsBytes/1024, 10)
	return inventorySection{"user_kib": kib, "project_kib": kib}, nil
}

func parseQuotaHardLimit(raw []byte, mount string) (string, error) {
	for line := range bytes.SplitSeq(raw, []byte("\n")) {
		fields := strings.Fields(string(line))
		if len(fields) >= 4 && fields[0] == mount {
			limit, err := strconv.ParseUint(fields[3], 10, 63)
			if err != nil {
				return "", fmt.Errorf("invalid quota hard limit")
			}
			return strconv.FormatUint(limit, 10), nil
		}
	}
	return "", fmt.Errorf("quota mount missing from report")
}
