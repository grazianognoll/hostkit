package cpanel

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/cronjobs"
)

type CronEntry struct {
	Line     int
	SiteID   int64
	Schedule string
	Command  string
	NextAt   int64
}

var cronEnvLine = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*[ \t]*=`)
var cronProgram = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]*$`)
var cronPath = regexp.MustCompile(`^[A-Za-z0-9_./+-]+$`)

func ReadCrontab(id string) ([]byte, error) {
	if !ValidID(id) {
		return nil, ErrStage
	}
	spool, _, err := Config()
	if err != nil {
		return nil, err
	}
	if err := validateSpool(spool); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(spool)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	directory, err := root.Lstat(id)
	if err != nil || !directory.IsDir() || !ownedSpool(directory) || directory.Mode().Perm() != 0700 {
		return nil, ErrStage
	}
	filename := filepath.Join(id, "crontab")
	info, err := root.Lstat(filename)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || !ownedSpool(info) || info.Mode().Perm() != 0600 || info.Size() > 1<<20 {
		return nil, ErrStage
	}
	f, err := root.Open(filename)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(opened, info) {
		return nil, ErrStage
	}
	raw, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil || len(raw) > 1<<20 {
		return nil, ErrStage
	}
	return raw, nil
}

// ConvertCrontab accepts the common command-and-arguments subset. Shell
// substitutions, quoting, pipelines and cron's percent syntax need review.
func ConvertCrontab(raw []byte, account string, sites map[string]int64, now time.Time, limit int) ([]CronEntry, []string) {
	var entries []CronEntry
	var report []string
	line, skipped := 0, 0
	for row := range bytes.SplitSeq(raw, []byte("\n")) {
		line++
		text := strings.TrimSpace(string(row))
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		entry, reason := convertCronLine(text, account, sites, now)
		if reason == "" && len(entries) >= limit {
			reason = "tenant cron job limit reached"
		}
		if reason != "" {
			skipped++
			if len(report) < 100 {
				report = append(report, fmt.Sprintf("Crontab line %d skipped: %s.", line, reason))
			}
			continue
		}
		entry.Line = line
		entries = append(entries, entry)
	}
	report = append(report, fmt.Sprintf("Crontab: %d disabled jobs created, %d entries skipped.", len(entries), skipped))
	return entries, report
}

func convertCronLine(text, account string, sites map[string]int64, now time.Time) (CronEntry, string) {
	var entry CronEntry
	if cronEnvLine.MatchString(text) {
		return entry, "environment directives require manual setup"
	}
	fields := 5
	if strings.HasPrefix(text, "@") {
		fields = 1
	}
	rest := text
	parts := make([]string, 0, fields)
	for range fields {
		end := strings.IndexAny(rest, " \t")
		if end < 0 {
			return entry, "unsupported schedule"
		}
		parts = append(parts, rest[:end])
		rest = strings.TrimLeft(rest[end:], " \t")
	}
	entry.Schedule = strings.Join(parts, " ")
	spec, err := cronjobs.Parse(entry.Schedule, "UTC")
	if err != nil {
		return entry, "unsupported schedule"
	}
	entry.NextAt = cronjobs.Next(spec, now)
	if entry.NextAt == 0 {
		return entry, "schedule has no upcoming occurrence"
	}
	if !cronjobs.ValidCommand(rest) || strings.ContainsAny(rest, "`$\\%;&|<>(){}*?[]~'\"") {
		return entry, "command requires manual shell conversion"
	}
	// A seconds field on an otherwise valid schedule must not become an
	// executable. Only accept executable names or documented binary paths.
	words := strings.Fields(rest)
	program := words[0]
	switch program {
	case "/usr/bin/php", "/usr/local/bin/php", "/usr/bin/node", "/usr/local/bin/node":
		words[0] = path.Base(program)
	default:
		if !cronProgram.MatchString(program) {
			return entry, "unsupported executable path"
		}
	}
	for index, word := range words[1:] {
		file := word
		prefix := ""
		if name, value, ok := strings.Cut(word, "="); ok && !strings.Contains(name, "/") {
			prefix, file = name+"=", value
		}
		for segment := range strings.SplitSeq(file, "/") {
			if segment == ".." {
				return entry, "path traverses outside its document root"
			}
		}
		if strings.Contains(file, "/") && (!cronPath.MatchString(file) || strings.Contains(file, "//")) {
			return entry, "unsupported absolute path"
		}
		if !strings.HasPrefix(file, "/") {
			continue
		}
		root, id := "", int64(0)
		for docroot, candidate := range sites {
			home := "/home/" + account + "/" + docroot
			if (file == home || strings.HasPrefix(file, home+"/")) && len(home) > len(root) {
				root, id = home, candidate
			}
		}
		if id == 0 || (entry.SiteID != 0 && entry.SiteID != id) {
			return entry, "no matching site or unsupported absolute path"
		}
		entry.SiteID = id
		words[index+1] = prefix + "/srv/site" + strings.TrimPrefix(file, root)
	}
	if entry.SiteID == 0 {
		entry.SiteID = sites["public_html"]
	}
	if entry.SiteID == 0 {
		return entry, "no matching site for the command"
	}
	entry.Command = strings.Join(words, " ")
	return entry, ""
}
