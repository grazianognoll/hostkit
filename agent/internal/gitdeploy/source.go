package gitdeploy

import (
	"io/fs"
	"net"
	"net/url"
	"regexp"
	"strings"
)

type GitSource struct {
	Type   string `json:"type"`
	URL    string `json:"url"`
	Ref    string `json:"ref"`
	Subdir string `json:"subdir,omitempty"`
}

var gitHost = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)
var gitPath = regexp.MustCompile(`^/[a-zA-Z0-9_-][a-zA-Z0-9._/-]*$`)
var gitRef = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._/-]{0,254}$`)

func ValidGitRef(ref string) bool {
	if !gitRef.MatchString(ref) || strings.Contains(ref, "..") {
		return false
	}
	for component := range strings.SplitSeq(ref, "/") {
		if component == "" || strings.HasPrefix(component, "-") || strings.HasPrefix(component, ".") || strings.HasSuffix(component, ".") || strings.HasSuffix(component, ".lock") {
			return false
		}
	}
	return true
}

func ParseGitURL(raw string) (*url.URL, bool) {
	if after, ok := strings.CutPrefix(raw, "git@"); ok {
		host, path, split := strings.Cut(after, ":")
		if !split {
			return nil, false
		}
		raw = "ssh://git@" + host + "/" + path
	}
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 512 || u.Opaque != "" || u.Host != u.Hostname() ||
		!gitHost.MatchString(u.Host) || len(u.Host) > 253 || net.ParseIP(u.Host) != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || strings.ContainsAny(raw, "%#") || !gitPath.MatchString(u.Path) {
		return nil, false
	}
	for part := range strings.SplitSeq(strings.TrimPrefix(u.Path, "/"), "/") {
		if part == "" || strings.HasPrefix(part, "-") || part == "." || part == ".." {
			return nil, false
		}
	}
	return u, (u.Scheme == "https" && u.User == nil) || (u.Scheme == "ssh" && u.User != nil && u.User.String() == "git")
}

func (s *GitSource) Normalize() bool {
	u, ok := ParseGitURL(s.URL)
	if !ok || s.Type != "git" || !ValidGitRef(s.Ref) || !(s.Subdir == "" || (len(s.Subdir) <= 256 && fs.ValidPath(s.Subdir) && !strings.ContainsAny(s.Subdir, "\\\r\n\x00:") && !strings.HasPrefix(s.Subdir, "-"))) {
		return false
	}
	s.URL = u.String()
	return true
}

type Request struct {
	Source     GitSource `json:"source"`
	Credential string    `json:"credential,omitempty"`
	KnownHosts string    `json:"known_hosts,omitempty"`
}
