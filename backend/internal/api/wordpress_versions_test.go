package api

import "testing"

func TestNormalizeWordPressVersions(t *testing.T) {
	plugins, themes := 2, 0
	tests := []struct {
		name   string
		in     wordpressVersions
		wantOK bool
		latest string
		avail  string
	}{
		{
			name: "update available",
			in: wordpressVersions{
				Installed: "7.1.5", Available: "7.2", Latest: "7.2",
				PluginUpdates: &plugins, ThemeUpdates: &themes,
			},
			wantOK: true, latest: "7.2", avail: "7.2",
		},
		{
			name: "already up to date",
			in: wordpressVersions{
				Installed: "7.1.5", Available: "7.1.5", Latest: "7.1.5",
				PluginUpdates: &plugins, ThemeUpdates: &themes,
			},
			wantOK: true, latest: "7.1.5", avail: "7.1.5",
		},
		{
			name: "legacy available version fills latest",
			in: wordpressVersions{
				Installed: "7.1.6", Available: "7.2",
			},
			wantOK: true, latest: "7.2", avail: "7.2",
		},
		{
			name: "successful check without latest is rejected",
			in: wordpressVersions{
				Installed: "7.1.5",
			},
			wantOK: false,
		},
		{
			name: "failed check keeps installed version",
			in: wordpressVersions{
				Installed: "7.1.5", CheckFailed: true,
			},
			wantOK: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := normalizeWordPressVersions(tc.in)
			if ok != tc.wantOK {
				t.Fatalf("ok=%v, want %v (%+v)", ok, tc.wantOK, got)
			}
			if !ok {
				return
			}
			if got.Latest != tc.latest || got.Available != tc.avail {
				t.Fatalf("normalized versions = %+v", got)
			}
		})
	}
}
