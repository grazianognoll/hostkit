package jobs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/dnsprovider"
)

type deletionDNSFake struct {
	dnsprovider.Manual
	deleted []string
}

func (p *deletionDNSFake) DeleteManagedRecord(_ context.Context, _ string, id string, _ func(string) (bool, error)) error {
	p.deleted = append(p.deleted, id)
	p.Records = slices.DeleteFunc(p.Records, func(record dnsprovider.Record) bool { return record.ID == id })
	return nil
}

func TestDeletionDNSPreservesUnmanagedAndForeignRecords(t *testing.T) {
	owned := strings.Repeat("a", 32)
	const foreign = "foreign.example.test"
	p := &deletionDNSFake{Manual: dnsprovider.Manual{Records: []dnsprovider.Record{
		{ID: owned, Name: "example.test", Type: "MX", Comment: "managed-by:hostkit"},
		{ID: strings.Repeat("b", 32), Name: "example.test", Type: "AAAA"},
		{ID: strings.Repeat("c", 32), Name: foreign, Type: "MX", Comment: "managed-by:hostkit"},
	}}}
	check := func(name string) (bool, error) { return name != foreign, nil }
	found, err := managedDeletionRecords(t.Context(), p, "example.test", false, check)
	if err != nil || len(found) != 1 || len(p.deleted) != 0 {
		t.Fatalf("preview: records=%v deleted=%v err=%v", found, p.deleted, err)
	}
	for range 2 {
		if _, err := managedDeletionRecords(t.Context(), p, "example.test", true, check); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(p.deleted, []string{owned}) || len(p.Records) != 2 {
		t.Fatalf("deleted %v, left %v", p.deleted, p.Records)
	}
}
