package dnsprovider

import (
	"context"
	"errors"
	"strconv"
	"strings"
)

type Record struct {
	Tags     []string       `json:"tags,omitempty"`
	ID       string         `json:"id,omitempty"`
	Type     string         `json:"type"`
	Name     string         `json:"name"`
	Content  string         `json:"content"`
	TTL      int            `json:"ttl,omitempty"`
	Data     map[string]any `json:"-"`
	Priority uint16         `json:"priority,omitempty"`
	Comment  string         `json:"comment,omitempty"`
	Proxied  bool           `json:"proxied,omitempty"`
}

type Provider interface {
	ListRecords(context.Context, string) ([]Record, error)
	UpsertRecord(context.Context, string, Record) error
	DeleteRecord(context.Context, string, string) error
}

type Manual struct {
	Records []Record
}

var ErrManual = errors.New("publish these records at your DNS provider")

func (m Manual) ListRecords(_ context.Context, zone string) ([]Record, error) {
	var out []Record
	for _, record := range m.Records {
		if inZone(record.Name, zone) {
			out = append(out, record)
		}
	}
	return out, nil
}

func (Manual) UpsertRecord(context.Context, string, Record) error { return ErrManual }
func (Manual) DeleteRecord(context.Context, string, string) error { return ErrManual }

func dnsName(s string) string {
	return strings.ToLower(strings.TrimSuffix(s, "."))
}

func inZone(name, zone string) bool {
	name, zone = dnsName(name), dnsName(zone)
	return name == zone || strings.HasSuffix(name, "."+zone)
}

func CanonicalContent(typ, value string) string {
	switch typ {
	case "MX", "CNAME":
		return dnsName(value)
	case "TXT":
		if strings.HasPrefix(value, `"`) {
			var decoded strings.Builder
			rest := value
			for rest != "" {
				part, err := strconv.QuotedPrefix(rest)
				if err != nil {
					return value
				}
				unquoted, err := strconv.Unquote(part)
				if err != nil {
					return value
				}
				decoded.WriteString(unquoted)
				rest = strings.TrimSpace(rest[len(part):])
			}
			return decoded.String()
		}
	}
	return value
}

func TXTVersion(content string) string {
	content = strings.ToLower(strings.TrimSpace(content))
	end := strings.IndexAny(content, "; 	")
	if end >= 0 {
		return content[:end]
	}
	return content
}
