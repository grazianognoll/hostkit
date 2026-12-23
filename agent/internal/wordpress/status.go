package wordpress

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
)

type CoreStatus struct {
	PluginUpdates        *int   `json:"plugin_updates,omitempty"`
	ThemeUpdates         *int   `json:"theme_updates,omitempty"`
	ExtensionCheckFailed bool   `json:"extension_check_failed,omitempty"`
	InstalledVersion     string `json:"installed_version"`
	AvailableVersion     string `json:"available_version,omitempty"`
	LatestVersion        string `json:"latest_version,omitempty"`
	CheckFailed          bool   `json:"check_failed,omitempty"`
}

// AvailableVersion sends only the installed version to the official version
// service. The check shares the release transport's DNS and redirect policy.
func AvailableVersion(ctx context.Context, installed, deniedCIDRs string) (string, error) {
	if !ValidVersion(installed) {
		return "", errors.New("invalid installed WordPress version")
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	client, closeClient, err := guardedClient("api.wordpress.org", deniedCIDRs)
	if err != nil {
		return "", err
	}
	defer closeClient()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.wordpress.org/core/version-check/1.7/?version="+installed, nil)
	if err != nil {
		return "", err
	}
	response, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", errors.New("WordPress version service returned an error")
	}
	return parseVersionOffers(response.Body)
}

func parseVersionOffers(body io.Reader) (string, error) {
	var result struct {
		Offers []struct {
			Response string `json:"response"`
			Version  string `json:"version"`
			Current  string `json:"current"`
		} `json:"offers"`
	}
	const maxBytes = 64 << 10
	raw, err := io.ReadAll(io.LimitReader(body, maxBytes+1))
	if err != nil || len(raw) > maxBytes || json.Unmarshal(raw, &result) != nil || len(result.Offers) == 0 {
		return "", errors.New("invalid WordPress version response")
	}
	latest := ""
	for _, offer := range result.Offers {
		version := offer.Version
		if version == "" {
			version = offer.Current
		}
		switch offer.Response {
		case "upgrade", "autoupdate", "latest":
			if !ValidVersion(version) {
				return "", errors.New("invalid WordPress version offer")
			}
			if offer.Response == "upgrade" || offer.Response == "autoupdate" {
				return version, nil
			}
			if latest == "" {
				latest = version
			}
		}
	}
	if latest == "" {
		return "", errors.New("WordPress version response did not include a core offer")
	}
	return latest, nil
}
