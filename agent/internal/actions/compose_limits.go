package actions

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"regexp"

	"gopkg.in/yaml.v3"
)

type containerInput struct {
	adjustPHPBudget bool
	validatePHP     bool
	TotalCPU        int `json:"total_cpu_cores"`
	TotalMemory     int `json:"total_memory_mb"`
	TotalPIDs       int `json:"total_pids"`
	RuntimeSlots    int `json:"runtime_slots"`
	RuntimeServices int `json:"runtime_services"`
	allocated       *runtimeShare
	AccountInput
	CPU           float64          `json:"cpu_cores"`
	Memory        int              `json:"memory_mb"`
	PIDs          int              `json:"pids_limit"`
	Sites         []siteDeployment `json:"sites"`
	RecreateOnly  bool             `json:"recreate_only"`
	SiteID        int64            `json:"site_id"`
	HasPanelSites bool             `json:"has_panel_sites"`
	Retry         bool             `json:"retry"`
	KeepLower     bool             `json:"keep_lower_limits"`
}

type composeService struct {
	Image    string         `yaml:"image"`
	CPU      float64        `yaml:"cpus,omitempty"`
	Memory   string         `yaml:"mem_limit,omitempty"`
	Swap     string         `yaml:"memswap_limit,omitempty"`
	PIDs     int            `yaml:"pids_limit,omitempty"`
	User     string         `yaml:"user,omitempty"`
	ReadOnly bool           `yaml:"read_only,omitempty"`
	Security []string       `yaml:"security_opt,omitempty"`
	Drop     []string       `yaml:"cap_drop,omitempty"`
	Tmpfs    []string       `yaml:"tmpfs,omitempty"`
	Logging  composeLogging `yaml:"logging,omitempty"`
}

type composeLogging struct {
	Driver  string            `yaml:"driver"`
	Options map[string]string `yaml:"options"`
}

type composeManifest struct {
	Services      map[string]composeService `yaml:"services"`
	LegacyDomains *struct {
		Rules []string `yaml:"rules"`
	} `yaml:"x-hostkit-domains,omitempty"`
	Legacy struct {
		CPU    float64 `yaml:"cpu_cores"`
		Memory int     `yaml:"memory_mb"`
	} `yaml:"x-hostkit-resources,omitempty"`
}

var servicePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
var imagePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/:@-]{0,254}$`)

// Re-encode a closed schema. Values for isolation fields always come from
// signed input or stricter persisted limits, never from Compose directives.
func hardenedCompose(original []byte, req containerInput, update bool) ([]byte, error) {
	uid, err := req.uid()
	if err != nil {
		return nil, err
	}
	if req.CPU < .01 || req.CPU > 128 || math.IsNaN(req.CPU) || req.Memory < 16 || req.Memory > 262144 || req.PIDs < 16 || req.PIDs > 4096 {
		return nil, fmt.Errorf("invalid container resource limits")
	}
	decoder := yaml.NewDecoder(bytes.NewReader(original))
	decoder.KnownFields(true)
	var manifest composeManifest
	if err := decoder.Decode(&manifest); err != nil {
		return nil, fmt.Errorf("unsupported Compose manifest: %w", err)
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("Compose requires exactly one YAML document")
	}
	if len(manifest.Services) == 0 || len(manifest.Services) > 16 {
		return nil, fmt.Errorf("Compose requires between one and sixteen services")
	}
	for name, service := range manifest.Services {
		if !servicePattern.MatchString(name) || !imagePattern.MatchString(service.Image) {
			return nil, fmt.Errorf("invalid Compose service name or image")
		}
		cpu, memory, pids := req.CPU, req.Memory, req.PIDs
		if !update {
			var oldMemory int
			if service.CPU >= .01 {
				cpu = min(cpu, service.CPU)
			}
			if _, err := fmt.Sscanf(service.Memory, "%dm", &oldMemory); err == nil && oldMemory >= 16 {
				memory = min(memory, oldMemory)
			}
			if service.PIDs >= 16 {
				pids = min(pids, service.PIDs)
			}
		}
		manifest.Services[name] = limitedService(service.Image, uid, cpu, memory, pids)
	}
	manifest.Legacy.CPU, manifest.Legacy.Memory = 0, 0
	manifest.LegacyDomains = nil
	return yaml.Marshal(manifest)
}

func limitedService(image, uid string, cpu float64, memory, pids int) composeService {
	memLimit := fmt.Sprintf("%dm", memory)
	return composeService{
		Image: image, CPU: cpu, Memory: memLimit, Swap: memLimit, PIDs: pids,
		User: uid + ":" + uid, ReadOnly: true, Security: []string{"no-new-privileges:true"},
		Drop: []string{"ALL"}, Tmpfs: []string{"/tmp:rw,noexec,nosuid,nodev,mode=1777,size=64m"},
		Logging: composeLogging{Driver: "local", Options: map[string]string{"max-size": "10m", "max-file": "3"}},
	}
}

func (e *Executor) limitLegacyRuntime(ctx context.Context, home string, req containerInput, content []byte) ([]byte, error) {
	var manifest composeManifest
	if err := yaml.Unmarshal(content, &manifest); err != nil {
		return nil, err
	}
	services := make(map[string]bool, len(manifest.Services))
	for name := range manifest.Services {
		services[name] = true
	}
	share, stop, err := e.allocateRuntime(ctx, home, req, services, nil, len(services))
	if err != nil {
		return nil, err
	}
	for name, service := range manifest.Services {
		var memory int
		if _, err := fmt.Sscanf(service.Memory, "%dm", &memory); err != nil {
			return nil, err
		}
		service.CPU = min(service.CPU, share.cpu)
		service.PIDs = min(service.PIDs, share.pids)
		service.Memory = fmt.Sprintf("%dm", min(memory, share.memory))
		service.Swap = service.Memory
		manifest.Services[name] = service
	}
	if err := e.stopRuntimeTransition(ctx, stop); err != nil {
		return nil, err
	}
	return yaml.Marshal(manifest)
}
