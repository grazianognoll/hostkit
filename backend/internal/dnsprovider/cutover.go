package dnsprovider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

var ErrUnmanagedConflict = errors.New("unmanaged DNS records conflict with the cutover")

type CutoverChanges struct {
	Expected []Record     `json:"-"`
	Keep     []Record     `json:"-"`
	Create   []Record     `json:"create"`
	Delete   []Record     `json:"delete"`
	TTL      []CutoverTTL `json:"ttl"`
}

type CutoverTTL struct {
	Before Record `json:"before"`
	TTL    int    `json:"ttl"`
}

// ApplyCutover submits one batch after checking all touched records against a
// fresh provider read. Cloudflare applies batch writes in a database transaction.
func (c *Cloudflare) ApplyCutover(ctx context.Context, zone string, changes CutoverChanges) error {
	if len(changes.Create)+len(changes.Delete)+len(changes.TTL) == 0 {
		return nil
	}
	path, err := c.recordPath(ctx, zone)
	if err != nil {
		return err
	}
	records, err := pages[Record](ctx, c, path, url.Values{})
	if err != nil {
		return err
	}
	names := make(map[string]bool)
	parents := make(map[string]bool)
	include := func(name string) {
		name = dnsName(name)
		names[name] = true
		for name != zone && inZone(name, zone) {
			_, name, _ = strings.Cut(name, ".")
			if name != zone {
				parents[name] = true
			}
		}
	}
	for _, record := range changes.Create {
		include(record.Name)
	}
	for _, record := range changes.Delete {
		include(record.Name)
	}
	for _, change := range changes.TTL {
		include(change.Before.Name)
	}
	relevant := func(records []Record) []Record {
		var out []Record
		for _, record := range records {
			if names[dnsName(record.Name)] || (record.Type == "NS" && parents[dnsName(record.Name)]) {
				out = append(out, record)
			}
		}
		slices.SortFunc(out, func(a, b Record) int { return strings.Compare(a.ID, b.ID) })
		return out
	}
	if !slices.EqualFunc(relevant(changes.Expected), relevant(records), sameProviderRecord) {
		return ErrUnmanagedConflict
	}
	current := make(map[string]Record, len(records))
	for _, record := range records {
		current[record.ID] = record
	}
	body := make(map[string][]map[string]any)
	check := func(record Record) (Record, bool) {
		seen := current[record.ID]
		return seen, ValidRecordID(record.ID) && inZone(seen.Name, zone) && MailManaged(seen) &&
			sameProviderRecord(seen, record)
	}
	for _, record := range changes.Delete {
		if _, ok := check(record); !ok {
			return ErrUnmanagedConflict
		}
		body["deletes"] = append(body["deletes"], map[string]any{"id": record.ID})
		delete(current, record.ID)
	}
	for _, change := range changes.TTL {
		before, ok := check(change.Before)
		if !ok || before.Proxied {
			return ErrUnmanagedConflict
		}
		if change.TTL < 60 || change.TTL > 300 || change.TTL >= before.TTL {
			return fmt.Errorf("invalid cutover TTL")
		}
		body["patches"] = append(body["patches"], map[string]any{"id": before.ID, "ttl": change.TTL})
	}
	for _, record := range changes.Create {
		if !inZone(record.Name, zone) || record.Content == "" {
			return fmt.Errorf("invalid cutover record")
		}
		for _, seen := range current {
			if !MailManaged(seen) && CutoverSlot(seen) == CutoverSlot(record) && !slices.ContainsFunc(changes.Keep, func(kept Record) bool { return sameProviderRecord(seen, kept) }) {
				return ErrUnmanagedConflict
			}
			if dnsName(seen.Name) == dnsName(record.Name) && (seen.Type == "CNAME" || record.Type == "CNAME") {
				return ErrUnmanagedConflict
			}
		}
		content := record.Content
		entry := map[string]any{"name": record.Name, "type": record.Type, "ttl": record.TTL, "comment": managedComment}
		if len(record.Tags) > 0 {
			entry["tags"] = record.Tags
		}
		switch record.Type {
		case "A", "AAAA", "CNAME":
			entry["proxied"] = record.Proxied
		case "MX":
			entry["priority"] = record.Priority
		case "TXT":
			content = strconv.Quote(CanonicalContent("TXT", content))
		default:
			return fmt.Errorf("unsupported cutover record")
		}
		entry["content"] = content
		body["posts"] = append(body["posts"], entry)
	}
	_, err = c.call(ctx, http.MethodPost, path+"/batch", body)
	return err
}

func sameProviderRecord(a, b Record) bool {
	return a.ID == b.ID && a.Type == b.Type && dnsName(a.Name) == dnsName(b.Name) && a.Content == b.Content &&
		a.Priority == b.Priority && a.Proxied == b.Proxied && a.TTL == b.TTL && a.Comment == b.Comment && slices.Equal(a.Tags, b.Tags)
}

// CutoverSlot groups mutually exclusive values. Verification TXT records
// coexist with one another, while mail policy TXT records form single groups.
func CutoverSlot(record Record) string {
	name := dnsName(record.Name)
	switch record.Type {
	case "A", "AAAA", "CNAME":
		return name + " web"
	case "TXT":
		content := CanonicalContent("TXT", record.Content)
		switch version := TXTVersion(content); version {
		case "v=spf1", "v=dkim1", "v=dmarc1", "v=stsv1", "v=tlsrptv1":
			return name + " TXT " + version
		}
		return name + " TXT " + content
	}
	return name + " " + record.Type
}
