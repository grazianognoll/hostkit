package actions

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"regexp"
	"slices"

	"gopkg.in/yaml.v3"
)

type containerInput struct {
	AccountInput
	CPU       float64 `json:"cpu_cores"`
	Memory    int     `json:"memory_mb"`
	PIDs      int     `json:"pids_limit"`
	SiteIDs   []int64 `json:"site_ids"`
	KeepLower bool    `json:"keep_lower_limits"`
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
	Services map[string]composeService `yaml:"services"`
	Domains  struct {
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
		memLimit := fmt.Sprintf("%dm", memory)
		manifest.Services[name] = composeService{
			Image: service.Image, CPU: cpu, Memory: memLimit, Swap: memLimit, PIDs: pids,
			User: uid + ":" + uid, ReadOnly: true, Security: []string{"no-new-privileges:true"},
			Drop: []string{"ALL"}, Tmpfs: []string{"/tmp:rw,noexec,nosuid,nodev,mode=1777,size=64m"},
			Logging: composeLogging{Driver: "local", Options: map[string]string{"max-size": "10m", "max-file": "3"}},
		}
	}
	manifest.Legacy.CPU, manifest.Legacy.Memory = 0, 0
	// Domain metadata is ignored by Compose, but prevent environment substitution.
	for _, rule := range manifest.Domains.Rules {
		if bytes.ContainsRune([]byte(rule), '$') {
			return nil, fmt.Errorf("invalid Compose routing metadata")
		}
	}
	return yaml.Marshal(manifest)
}

// Site manifests share the tenant project so suspension and project ownership
// checks continue to cover every site. Namespaces prevent Compose file merging
// from replacing another site's service definitions.
func (e *Executor) siteComposeFiles(content []byte, ids []int64) ([]string, error) {
	if len(ids) > 256 {
		return nil, fmt.Errorf("too many sites in tenant project")
	}
	if len(ids) == 0 {
		return []string{"compose.yml"}, nil
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	for i, id := range ids {
		if id <= 0 || i > 0 && ids[i-1] == id {
			return nil, fmt.Errorf("invalid tenant site IDs")
		}
	}
	var manifest composeManifest
	if err := yaml.Unmarshal(content, &manifest); err != nil {
		return nil, err
	}
	files := make([]string, 0, len(ids))
	for _, id := range ids {
		site := manifest
		site.Services = make(map[string]composeService, len(manifest.Services))
		for name, service := range manifest.Services {
			site.Services[fmt.Sprintf("site-%d-%s", id, name)] = service
		}
		rendered, err := yaml.Marshal(site)
		if err != nil {
			return nil, err
		}
		path := filepath.Join(".hostkit", fmt.Sprintf("site-%d.yml", id))
		if err := atomicWrite(e.files, path, rendered, 0600); err != nil {
			return nil, err
		}
		files = append(files, path)
	}
	return files, nil
}
