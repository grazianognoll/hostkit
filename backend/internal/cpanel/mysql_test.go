package cpanel

import (
	"strings"
	"testing"
)

func TestParseMySQLAccounts(t *testing.T) {
	native := "*" + strings.Repeat("AB", 20)
	caching := "$A$005$" + strings.Repeat("X", 63)
	raw := "GRANT SELECT ON `example_wp`.* TO 'example_wp'@'localhost' IDENTIFIED BY PASSWORD '" + native + "';\n" +
		"CREATE USER 'example_api'@'localhost' IDENTIFIED WITH 'caching_sha2_password' AS '" + caching + "';\n" +
		"GRANT FILE ON *.* TO 'example_wp'@'localhost';\n" +
		"GRANT ALL ON `foreign`.* TO 'example_wp'@'%' WITH GRANT OPTION;\n" +
		"CREATE USER 'example_reset'@'localhost' IDENTIFIED BY 'plaintext';\n"
	got := ParseMySQLAccounts(raw)
	if account := got["example_wp"]; account.Plugin != "mysql_native_password" || account.Hash != native ||
		len(account.Grants) != 1 || account.Grants[0] != (MySQLGrant{"example_wp", "SELECT"}) {
		t.Fatal("native credential or grant mapping is incorrect")
	}
	if account := got["example_api"]; account.Plugin != "caching_sha2_password" || account.Hash != caching {
		t.Fatal("caching credential mapping is incorrect")
	}
	if account := got["example_reset"]; account.Plugin != "" || account.Hash != "" || len(account.Grants) != 0 {
		t.Fatal("plaintext credential was accepted")
	}
	got = ParseMySQLAccounts(raw + "CREATE USER 'example_wp'@'localhost' IDENTIFIED WITH mysql_native_password AS '*" + strings.Repeat("CD", 20) + "';\n")
	if got["example_wp"].Hash != "" {
		t.Fatal("conflicting hashes must require a reset")
	}
}

func TestManualZoneRecords(t *testing.T) {
	var inv inventory
	inv.zone("example.org", []byte("$TTL 300\n@ IN MX 10 Mail.Example.ORG.\n_x IN TXT \"one\" \"two\"\n"+
		"elsewhere.net. IN A 192.0.2.1\n@ IN NS ns.example.org.\n"))
	zone := inv.plan.Zones[0]
	if len(zone.Records) != 3 || len(zone.ManualRecords) != 2 {
		t.Fatal("unexpected original and manual DNS record counts")
	}
	mx, txt := zone.ManualRecords[0], zone.ManualRecords[1]
	if mx.Name != "example.org" || mx.Type != "MX" || mx.TTL != 300 || mx.Priority != 10 || mx.Content != "mail.example.org" ||
		txt.Name != "_x.example.org" || txt.Content != "onetwo" {
		t.Fatal("incorrect manual DNS records")
	}
}
