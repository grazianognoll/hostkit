package dnsprovider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
)

var recordID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func ValidRecordID(id string) bool { return recordID.MatchString(id) }

var ErrRecordNotFound = errors.New("DNS record not found")

// ZoneEditor is separate from mail reconciliation, which owns only its marked records.
type ZoneEditor interface {
	ListRecords(context.Context, string) ([]Record, error)
	ChangeRecord(context.Context, string, string, *Record, func(Record) error) (Record, error)
}

func (c *Cloudflare) ChangeRecord(ctx context.Context, zone, id string, want *Record, check func(Record) error) (Record, error) {
	var current Record
	if (id != "" && !ValidRecordID(id)) || (id == "" && want == nil) {
		return current, ErrRecordNotFound
	}
	if want != nil && (!inZone(want.Name, zone) || want.Comment != "") {
		return current, fmt.Errorf("invalid DNS record")
	}
	path, err := c.recordPath(ctx, zone)
	if err != nil {
		return current, err
	}
	method := http.MethodPost
	if id != "" {
		path += "/" + url.PathEscape(id)
		res, err := c.call(ctx, http.MethodGet, path, nil)
		if errors.Is(err, ErrRecordNotFound) {
			return current, err
		}
		if err != nil {
			return current, err
		}
		if json.Unmarshal(res.Result, &current) != nil || current.ID != id || !inZone(current.Name, zone) {
			return current, ErrRecordNotFound
		}
		if current.Comment == managedComment {
			return current, ErrRecordNotFound
		}
		if err := check(current); err != nil {
			return current, err
		}
		if want == nil {
			_, err := c.call(ctx, http.MethodDelete, path, nil)
			return current, err
		}
		method = http.MethodPatch
	}
	body := map[string]any{"name": want.Name, "type": want.Type, "ttl": want.TTL}
	switch want.Type {
	case "SRV", "CAA":
		body["data"] = want.Data
	case "TXT":
		body["content"] = strconv.Quote(want.Content)
	default:
		body["content"] = want.Content
	}
	if want.Type == "MX" {
		body["priority"] = want.Priority
	}
	if want.Type == current.Type && (want.Type == "A" || want.Type == "AAAA" || want.Type == "CNAME") {
		body["proxied"] = current.Proxied
	}
	res, err := c.call(ctx, method, path, body)
	if err != nil {
		return current, err
	}
	if json.Unmarshal(res.Result, &current) != nil || !ValidRecordID(current.ID) || !inZone(current.Name, zone) {
		return current, fmt.Errorf("invalid Cloudflare record response")
	}
	return current, nil
}

func MailManaged(record Record) bool { return record.Comment == managedComment }
