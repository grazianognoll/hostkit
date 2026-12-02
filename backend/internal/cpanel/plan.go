package cpanel

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/dnsprovider"
	"github.com/miekg/dns"
	"go.yaml.in/yaml/v2"
)

type Plan struct {
	RestoreCron         bool              `json:"restore_cron,omitempty"`
	RestoreTLS          bool              `json:"restore_tls,omitempty"`
	RestoreMail         bool              `json:"restore_mail,omitempty"`
	RestoreMySQL        bool              `json:"restore_mysql,omitempty"`
	SourcePlan          string            `json:"source_plan,omitempty"`
	DatabaseMapping     map[string]string `json:"database_mapping,omitempty"`
	DatabaseUserMapping map[string]string `json:"database_user_mapping,omitempty"`
	MailboxMapping      map[string]string `json:"mailbox_mapping,omitempty"`
	Account             string            `json:"account"`
	TenantSuggestion    string            `json:"tenant_suggestion"`
	Version             string            `json:"version,omitempty"`
	QuotaBytes          int64             `json:"quota_bytes,omitempty"`
	Domains             []Domain          `json:"domains,omitempty"`
	Databases           []string          `json:"databases,omitempty"`
	DatabaseUserSchemes map[string]string `json:"database_user_schemes,omitempty"`
	DatabaseUsers       []string          `json:"database_users,omitempty"`
	Mailboxes           []Mailbox         `json:"mailboxes,omitempty"`
	Forwarders          []Forwarder       `json:"forwarders,omitempty"`
	Zones               []Zone            `json:"zones,omitempty"`
	Certificates        []string          `json:"certificates,omitempty"`
	Cron                bool              `json:"cron"`
	Unsupported         []string          `json:"unsupported,omitempty"`
	Warnings            []string          `json:"warnings,omitempty"`
	Conflicts           []string          `json:"conflicts,omitempty"`
}

type Domain struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Docroot string `json:"docroot,omitempty"`
	Runtime string `json:"runtime"`
	Version string `json:"runtime_version,omitempty"`
}

type Mailbox struct {
	Address string `json:"address"`
	Scheme  string `json:"password_scheme,omitempty"`
	Maildir bool   `json:"maildir"`
}

type Forwarder struct {
	Source      string `json:"source"`
	Destination string `json:"destination"`
}

type Zone struct {
	Name          string               `json:"name"`
	Records       []string             `json:"records,omitempty"`
	ManualRecords []dnsprovider.Record `json:"manual_records,omitempty"`
}

var (
	accountName   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)
	backupWrapper = regexp.MustCompile(`^backup-[0-9][0-9._-]*_([a-zA-Z0-9][a-zA-Z0-9_-]{0,63})$`)
	sqlName       = regexp.MustCompile(`^[a-zA-Z0-9_]{1,64}$`)
	safeLocal     = regexp.MustCompile(`^[a-zA-Z0-9_+%-]+(?:\.[a-zA-Z0-9_+%-]+)*$`)
	phpName       = regexp.MustCompile(`^(?:ea-php|alt-php)([0-9])([0-9]{1,2})$`)
	versionFormat = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+){0,3}$`)
	mysqlGrant    = regexp.MustCompile("(?im)^GRANT[ \\t]+[^;\\r\\n]+?[ \\t]+TO[ \\t]+['\x60]([a-zA-Z0-9_]{1,64})['\x60][ \\t]*@")
)

var mysqlCreateAccount = regexp.MustCompile("(?i)^CREATE[ \t]+USER[ \t]+(?:IF NOT EXISTS[ \t]+)?['` ]?([a-zA-Z0-9_]{1,64})['`]?[ \t]*@")
var mysqlNativeCredential = regexp.MustCompile(`(?i)\bIDENTIFIED[ \t]+(?:BY[ \t]+PASSWORD|WITH[ \t]+['"]?mysql_native_password['"]?[ \t]+AS)[ \t]+'\*[0-9a-f]{40}'[ \t]*;`)
var mysqlCachingCredential = regexp.MustCompile(`(?i)\bIDENTIFIED[ \t]+WITH[ \t]+['"]?caching_sha2_password['"]?[ \t]+AS[ \t]+'\$A\$[0-9]{3}\$[^'\r\n]{60,65}'[ \t]*;`)

func mysqlCredentialScheme(statement string) string {
	switch {
	case mysqlNativeCredential.MatchString(statement):
		return "mysql_native_password"
	case mysqlCachingCredential.MatchString(statement):
		return "caching_sha2_password"
	}
	return ""
}

type inventory struct {
	tree        map[string]bool
	zoneRecords int
	plan        Plan
	wrapper     string
	files       map[string][]byte
	seen        []string
	appHints    map[string]bool
	maildirs    map[string]bool
	bytes       int64
}

func Inspect(ctx context.Context, input io.Reader, limits Limits) (Plan, error) {
	inv := inventory{tree: make(map[string]bool), files: make(map[string][]byte), appHints: make(map[string]bool), maildirs: make(map[string]bool)}
	if err := readArchive(ctx, input, limits, inv.visit); err != nil {
		return Plan{}, err
	}
	return inv.build()
}

func (inv *inventory) visit(name string, h *tar.Header, body io.Reader) error {
	if name == "." {
		if h.Typeflag != tar.TypeDir {
			return ErrArchive
		}
		return nil
	}
	first, rest, split := strings.Cut(name, "/")
	if inv.wrapper == "" {
		if !rootMember(first) {
			if wrapperAccount(first) == "" {
				return ErrArchive
			}
			inv.wrapper = first
		} else {
			inv.wrapper = "."
		}
	}
	if inv.wrapper != "." {
		if first != inv.wrapper {
			return ErrArchive
		}
		if !split {
			if h.Typeflag != tar.TypeDir {
				return ErrArchive
			}
			return nil
		}
		name = rest
		first, _, _ = strings.Cut(name, "/")
	} else if !rootMember(first) && h.Typeflag != tar.TypeDir {
		// Unwrapped pkgacct archives may carry supplemental root members.
		if _, resemblesWrapped := strings.CutPrefix(first, "cpmove-"); resemblesWrapped {
			return ErrArchive
		}
	}
	if h.Typeflag == tar.TypeLink || h.Typeflag == tar.TypeSymlink {
		inv.appHints["Archive links are skipped. Review linked content before cutover."] = true
		return nil
	}
	if rootMember(first) {
		inv.tree[first] = true
	}
	parts := strings.Split(name, "/")
	specific := metadataMember(parts)
	inventoryPath := specific || len(parts) == 1 ||
		(len(parts) == 2 && first == "mysql") ||
		(h.Typeflag == tar.TypeReg && (slices.Contains([]string{"psql", "sslcerts", "sslkeys", "apache_tls"}, first) ||
			strings.HasPrefix(name, "homedir/ssl/")))
	if addr := maildirAddress(parts); addr != "" {
		if len(inv.maildirs) < 10000 {
			inv.maildirs[addr] = true
		} else if !inv.maildirs[addr] {
			warn(&inv.plan, "Maildir inventory was truncated.")
		}
	}
	if inventoryPath {
		if len(inv.seen) >= 20000 {
			return ErrLimit
		}
		inv.seen = append(inv.seen, name)
	}
	if first == "homedir" {
		switch path.Base(name) {
		case ".htaccess", "cgi-bin":
			inv.appHints["Apache .htaccess or CGI settings require manual migration to HostKit."] = true
		case "package.json", "requirements.txt", "Gemfile", "passenger_wsgi.py":
			inv.appHints["Review Node, Python, or Ruby application runtime and dependencies."] = true
		}
	}
	if !specific || h.Typeflag != tar.TypeReg {
		return nil
	}
	if h.Size > 4<<20 || inv.bytes+h.Size > 32<<20 {
		return ErrLimit
	}
	if _, exists := inv.files[name]; exists {
		return ErrArchive
	}
	raw, err := io.ReadAll(body)
	if err != nil {
		return ErrArchive
	}
	inv.files[name] = raw
	inv.bytes += h.Size
	return nil
}

func rootMember(first string) bool {
	switch first {
	case "version", "cp", "shadow", "quota", "homedir", "mysql", "mysql.sql", "psql", "dnszones", "userdata",
		"addons", "pds", "sds", "sds2", "va", "vf", "vad", "cron", "apache_tls", "sslcerts", "sslkeys",
		"domainkeys", "mm", "mma", "meta", "digestshadow", "reseller", "ccs", "userdata_ssl":
		return true
	}
	return false
}

func metadataMember(parts []string) bool {
	switch len(parts) {
	case 1:
		return slices.Contains([]string{"version", "quota", "addons", "pds", "sds", "sds2", "mysql.sql"}, parts[0])
	case 2:
		return slices.Contains([]string{"cp", "userdata", "va", "dnszones"}, parts[0]) ||
			parts[0] == "meta" && parts[1] == "dbprefix"
	case 4:
		return parts[0] == "homedir" && parts[1] == "etc" &&
			(parts[3] == "passwd" || parts[3] == "shadow")
	}
	return false
}

func wrapperAccount(wrapper string) string {
	if match := backupWrapper.FindStringSubmatch(wrapper); match != nil {
		return match[1]
	}
	wrapper = strings.TrimPrefix(wrapper, "cpmove-")
	if accountName.MatchString(wrapper) {
		return wrapper
	}
	return ""
}

func warn(plan *Plan, warning string) {
	if !slices.Contains(plan.Warnings, warning) {
		plan.Warnings = append(plan.Warnings, warning)
	}
}

func (inv *inventory) build() (Plan, error) {
	p := &inv.plan
	p.Account = wrapperAccount(inv.wrapper)
	var primary string
	var settings bool
	keys := make([]string, 0, len(inv.files))
	for name := range inv.files {
		keys = append(keys, name)
	}
	slices.Sort(keys)
	for _, name := range keys {
		if !strings.HasPrefix(name, "cp/") {
			continue
		}
		source := path.Base(name)
		if !accountName.MatchString(source) || settings || (p.Account != "" && p.Account != source) {
			return Plan{}, ErrArchive
		}
		p.Account, settings = source, true
		for line := range strings.Lines(string(inv.files[name])) {
			key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
			switch key {
			case "USER":
				if value != source {
					return Plan{}, ErrArchive
				}
			case "DNS":
				primary = hostname(value)
			case "PLAN":
				if accountName.MatchString(value) {
					p.SourcePlan = value
				}
			}
		}
	}
	if p.Account == "" || (!settings && len(inv.files["version"]) == 0 && inv.files["userdata/main"] == nil) {
		return Plan{}, ErrArchive
	}
	p.TenantSuggestion = "cPanel " + p.Account
	if !settings {
		warn(p, "Account settings are missing.")
	}
	if version := strings.TrimSpace(string(inv.files["version"])); len(version) <= 32 && versionFormat.MatchString(version) {
		p.Version = version
		major, _, _ := strings.Cut(version, ".")
		if n, _ := strconv.Atoi(major); n > 102 {
			warn(p, "Archive version is newer than the documented baseline. Review the inventory.")
		}
	} else {
		warn(p, "Archive version is missing or unrecognized.")
	}
	if data := inv.files["quota"]; len(data) != 0 {
		value, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
		if err != nil || value < 0 {
			warn(p, "Disk quota could not be read.")
		} else {
			p.QuotaBytes = value
		}
	}
	if prefix := strings.TrimSpace(string(inv.files["meta/dbprefix"])); prefix != "" && prefix != p.Account && prefix != p.Account+"_" {
		warn(p, "Archive specifies a nonstandard database prefix.")
	}
	inv.domains(primary, keys)
	inv.services(keys)
	inv.artifacts()
	for item := range inv.appHints {
		p.Unsupported = append(p.Unsupported, item)
	}
	if len(p.Certificates) > 0 {
		p.Unsupported = append(p.Unsupported, "Archived TLS layouts without a hostname-named certificate and key")
	}
	if len(p.Databases) > 0 {
		warn(p, "Update application connection strings after remapping database names and users.")
	}
	slices.Sort(p.Unsupported)
	p.Unsupported = slices.Compact(p.Unsupported)
	return *p, nil
}

func hostname(value string) string {
	value = strings.TrimSpace(value)
	if strings.IndexFunc(value, func(r rune) bool { return r > 127 }) >= 0 {
		return ""
	}
	value = strings.TrimSuffix(strings.ToLower(value), ".")
	if len(value) > 235 || !strings.Contains(value, ".") {
		return ""
	}
	for _, label := range strings.Split(value, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return ""
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return ""
			}
		}
	}
	return value
}

// Accept only the shallow scalar and list forms used by cPanel userdata.
// Reject aliases so metadata cannot expand into large object graphs.
func decodeYAML(raw []byte, target any) bool {
	if len(raw) == 0 || bytes.ContainsAny(raw, "&*") {
		return false
	}
	return yaml.Unmarshal(raw, target) == nil
}

func (inv *inventory) domains(primary string, files []string) {
	p := &inv.plan
	kinds := make(map[string]string)
	roots := make(map[string]string)
	var main struct {
		Main       string            `yaml:"main_domain"`
		Addons     map[string]string `yaml:"addon_domains"`
		Parked     []string          `yaml:"parked_domains"`
		Subdomains []string          `yaml:"sub_domains"`
	}
	if decodeYAML(inv.files["userdata/main"], &main) && primary == "" {
		primary = hostname(main.Main)
	}
	add := func(raw, kind string) {
		if name := hostname(raw); name != "" && len(kinds) < 4096 {
			kinds[name] = kind
		}
	}
	for _, name := range main.Subdomains {
		add(name, "subdomain")
	}
	for _, name := range main.Parked {
		add(name, "parked")
	}
	for name := range main.Addons {
		add(name, "addon")
	}
	for _, file := range []struct{ name, kind string }{{"sds", "subdomain"}, {"sds2", "subdomain"}, {"pds", "parked"}, {"addons", "addon"}} {
		for line := range strings.Lines(string(inv.files[file.name])) {
			fields := strings.Fields(strings.NewReplacer("=", " ", ":", " ", "==", " ").Replace(line))
			if len(fields) == 0 {
				continue
			}
			add(fields[0], file.kind)
			if len(fields) > 1 {
				last := fields[len(fields)-1]
				if root := docroot(p.Account, last); root != "" && (strings.Contains(last, "/") || last == "public_html") {
					if name := hostname(fields[0]); name != "" && kinds[name] != "" {
						roots[name] = root
					}
				}
			}
		}
	}
	if primary != "" {
		kinds[primary] = "primary"
		if roots[primary] == "" {
			roots[primary] = "public_html"
		}
	} else {
		warn(p, "Primary domain is missing or invalid.")
	}
	runtimes := make(map[string]string)
	for _, name := range files {
		if !strings.HasPrefix(name, "userdata/") || name == "userdata/main" || strings.HasSuffix(name, "_SSL") || strings.HasSuffix(name, ".cache") {
			continue
		}
		domain := hostname(path.Base(name))
		var vhost struct {
			Name string `yaml:"servername"`
			Root string `yaml:"documentroot"`
			PHP  string `yaml:"phpversion"`
		}
		if domain == "" || !decodeYAML(inv.files[name], &vhost) || (vhost.Name != "" && hostname(vhost.Name) != domain) {
			continue
		}
		if kinds[domain] == "" {
			if len(kinds) >= 4096 {
				warn(p, "Domain inventory was truncated.")
				continue
			}
			kinds[domain] = "additional"
		}
		if vhost.Root != "" {
			roots[domain] = docroot(p.Account, vhost.Root)
			if roots[domain] == "" {
				warn(p, "A domain document root is outside the archived home or invalid.")
			}
		}
		runtimes[domain] = vhost.PHP
	}
	names := make([]string, 0, len(kinds))
	for name := range kinds {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		root, php := roots[name], runtimes[name]
		if root != "" && blockedWebRoot(root) {
			root = ""
			warn(p, "A domain document root points at a private account directory.")
		}
		if kinds[name] == "parked" && root == "" {
			root, php = roots[primary], runtimes[primary]
		}
		if root == "" {
			warn(p, "At least one domain has no usable document root and will be skipped.")
		}
		version, exact := phpVersion(php)
		if !exact {
			warn(p, "At least one PHP runtime was mapped to a supported HostKit version.")
		}
		p.Domains = append(p.Domains, Domain{name, kinds[name], root, "php", version})
	}
}

func docroot(account, value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "/") {
		parts := strings.SplitN(strings.TrimPrefix(value, "/"), "/", 3)
		if len(parts) != 3 || !regexpHome(parts[0]) || parts[1] != account {
			return ""
		}
		value = parts[2]
	}
	clean, ok := normalize(value)
	if !ok || clean == "." {
		return ""
	}
	return clean
}

func regexpHome(value string) bool {
	suffix, found := strings.CutPrefix(value, "home")
	return found && strings.Trim(suffix, "0123456789") == ""
}

func phpVersion(value string) (string, bool) {
	candidate := phpName.FindStringSubmatch(strings.ToLower(strings.TrimSpace(value)))
	if candidate == nil {
		return "8.4", false
	}
	major, _ := strconv.Atoi(candidate[1])
	minor, _ := strconv.Atoi(candidate[2])
	version := major*100 + minor
	n := min(4, max(2, version-800))
	return fmt.Sprintf("8.%d", n), version == 800+n
}

func address(local, domain string) string {
	if len(local) > 64 || !safeLocal.MatchString(local) || hostname(domain) == "" {
		return ""
	}
	return strings.ToLower(local) + "@" + hostname(domain)
}

func (inv *inventory) services(files []string) {
	p := &inv.plan
	mailboxes := make(map[string]Mailbox)
	for addr := range inv.maildirs {
		mailboxes[addr] = Mailbox{Address: addr, Maildir: true}
	}
	for _, name := range inv.seen {
		part := strings.Split(name, "/")
		if len(part) == 2 && part[0] == "mysql" && strings.HasSuffix(part[1], ".sql") {
			db := strings.TrimSuffix(part[1], ".sql")
			if sqlName.MatchString(db) {
				p.Databases = append(p.Databases, db)
			} else {
				warn(p, "A MySQL dump has an invalid database name.")
			}
		}

	}
	slices.Sort(p.Databases)
	p.Databases = slices.Compact(p.Databases)
	seenDBUsers := make(map[string]bool)
	hashSchemes := make(map[string]string)
	for line := range strings.Lines(string(inv.files["mysql.sql"])) {
		match := mysqlGrant.FindStringSubmatch(line)
		if match == nil {
			match = mysqlCreateAccount.FindStringSubmatch(line)
		}
		if match == nil || len(seenDBUsers) >= 10000 && !seenDBUsers[match[1]] {
			continue
		}
		user := match[1]
		seenDBUsers[user] = true
		scheme := mysqlCredentialScheme(line)
		if prior, exists := hashSchemes[user]; exists && scheme != "" && prior != scheme {
			hashSchemes[user] = "conflicting formats"
		} else if scheme != "" {
			hashSchemes[user] = scheme
		}
	}
	for user := range seenDBUsers {
		p.DatabaseUsers = append(p.DatabaseUsers, user)
	}
	if len(hashSchemes) > 0 {
		p.DatabaseUserSchemes = hashSchemes
	}
	slices.Sort(p.DatabaseUsers)
	p.DatabaseUsers = slices.Compact(p.DatabaseUsers)
	for _, name := range files {
		part := strings.Split(name, "/")
		switch {
		case len(part) == 4 && part[0] == "homedir" && part[1] == "etc":
			for line := range strings.Lines(string(inv.files[name])) {
				fields := strings.SplitN(strings.TrimSpace(line), ":", 3)
				if len(fields) < 2 {
					continue
				}
				addr := address(fields[0], part[2])
				if addr == "" {
					continue
				}
				if _, exists := mailboxes[addr]; !exists && len(mailboxes) >= 10000 {
					warn(p, "Mailbox inventory was truncated.")
					continue
				}
				box := mailboxes[addr]
				box.Address = addr
				if part[3] == "shadow" {
					box.Scheme = passwordScheme(fields[1])
				}
				mailboxes[addr] = box
			}
		case len(part) == 2 && part[0] == "va":
			for line := range strings.Lines(string(inv.files[name])) {
				local, targets, ok := strings.Cut(line, ":")
				if !ok {
					continue
				}
				local = strings.TrimSpace(local)
				if before, after, ok := strings.Cut(local, "@"); ok && hostname(after) == hostname(part[1]) {
					local = before
				}
				source := address(local, part[1])
				for target := range strings.SplitSeq(targets, ",") {
					if len(p.Forwarders) >= 10000 {
						break
					}
					local, domain, _ := strings.Cut(strings.TrimSpace(target), "@")
					destination := address(local, domain)
					if source == "" || destination == "" {
						warn(p, "Catch-all or non-address forwarding rules require manual review.")
						continue
					}
					p.Forwarders = append(p.Forwarders, Forwarder{source, destination})
					if len(p.Forwarders) >= 10000 {
						break
					}
				}
				if len(p.Forwarders) >= 10000 {
					warn(p, "Forwarder inventory was truncated.")
					break
				}
			}
		case len(part) == 2 && part[0] == "dnszones" && strings.HasSuffix(part[1], ".db"):
			if domain := hostname(strings.TrimSuffix(part[1], ".db")); domain != "" {
				inv.zone(domain, inv.files[name])
			}
		}
	}
	for _, box := range mailboxes {
		p.Mailboxes = append(p.Mailboxes, box)
	}
	slices.SortFunc(p.Mailboxes, func(a, b Mailbox) int { return strings.Compare(a.Address, b.Address) })
	if len(p.Mailboxes) == 0 {
		warn(p, "No mailbox inventory was found. The archive may omit mail.")
	}
}

var (
	sha512Crypt = regexp.MustCompile(`^\$6\$(rounds=[0-9]{1,9}\$)?[./a-zA-Z0-9]{1,16}\$[./a-zA-Z0-9]{86}$`)
	sha256Crypt = regexp.MustCompile(`^\$5\$(rounds=[0-9]{1,9}\$)?[./a-zA-Z0-9]{1,16}\$[./a-zA-Z0-9]{43}$`)
	md5Crypt    = regexp.MustCompile(`^\$1\$[./a-zA-Z0-9]{1,8}\$[./a-zA-Z0-9]{22}$`)
	bcryptCrypt = regexp.MustCompile(`^\$2[aby]\$(0[4-9]|[12][0-9]|3[01])\$[./a-zA-Z0-9]{53}$`)
)

func passwordScheme(hash string) string {
	// Only the scheme is retained. The raw source hash stays in the archive.
	switch {
	case sha512Crypt.MatchString(hash):
		return "SHA512-CRYPT"
	case sha256Crypt.MatchString(hash):
		return "SHA256-CRYPT"
	case md5Crypt.MatchString(hash):
		return "MD5-CRYPT"
	case bcryptCrypt.MatchString(hash):
		return "BLF-CRYPT"
	}
	return ""
}

func (inv *inventory) zone(name string, data []byte) {
	p := &inv.plan
	zone := Zone{Name: name}
	parser := dns.NewZoneParser(bytes.NewReader(data), dns.Fqdn(name), "")
	parser.SetIncludeAllowed(false)
	for rr, ok := parser.Next(); ok; rr, ok = parser.Next() {
		if len(zone.Records) >= 2000 || len(p.Zones) >= 200 || inv.zoneRecords >= 20000 {
			warn(p, "DNS record inventory was truncated.")
			break
		}
		if !dns.IsSubDomain(dns.Fqdn(name), rr.Header().Name) {
			warn(p, "A DNS zone contains records outside its origin.")
			continue
		}
		if record := rr.String(); len(record) <= 4096 {
			zone.Records = append(zone.Records, record)
			if manual, ok := manualZoneRecord(rr); ok {
				zone.ManualRecords = append(zone.ManualRecords, manual)
			}
			inv.zoneRecords++
		} else {
			warn(p, "An oversized DNS record was omitted.")
		}
	}
	if parser.Err() != nil {
		warn(p, "A BIND zone could not be fully parsed.")
	}
	if len(p.Zones) < 200 {
		p.Zones = append(p.Zones, zone)
	}
}

func manualZoneRecord(rr dns.RR) (dnsprovider.Record, bool) {
	header := rr.Header()
	record := dnsprovider.Record{
		Type: dns.TypeToString[header.Rrtype],
		Name: strings.ToLower(strings.TrimSuffix(header.Name, ".")),
		TTL:  int(header.Ttl),
	}
	if header.Class != dns.ClassINET {
		return record, false
	}
	switch rr := rr.(type) {
	case *dns.A:
		record.Content = rr.A.String()
	case *dns.AAAA:
		record.Content = rr.AAAA.String()
	case *dns.CNAME:
		record.Content = dnsprovider.CanonicalContent(record.Type, rr.Target)
	case *dns.MX:
		record.Content = dnsprovider.CanonicalContent(record.Type, rr.Mx)
		record.Priority = rr.Preference
	case *dns.TXT:
		record.Content = strings.Join(rr.Txt, "")
	default:
		return record, false
	}
	return record, true
}

func (inv *inventory) artifacts() {
	p := &inv.plan
	tree := inv.tree
	for _, name := range inv.seen {
		first, _, _ := strings.Cut(name, "/")
		if name != first && (first == "sslcerts" || first == "sslkeys" || first == "apache_tls" || strings.HasPrefix(name, "homedir/ssl/")) {
			p.Certificates = append(p.Certificates, name)
		}
		if first == "psql" && name != first {
			p.Unsupported = append(p.Unsupported, "PostgreSQL dump: "+path.Base(name))
		}
	}
	slices.Sort(p.Certificates)
	p.Certificates = slices.Compact(p.Certificates)
	for _, item := range []struct{ key, label string }{
		{"mm", "Mailman lists"}, {"mma", "Mailman archives"}, {"vf", "Exim filters"},
		{"vad", "Mail domain aliases"}, {"ccs", "CCS calendars"}, {"digestshadow", "WebDisk credentials"},
		{"reseller", "Reseller ACLs"}, {"domainkeys", "Original DKIM signing keys"},
	} {
		if tree[item.key] {
			p.Unsupported = append(p.Unsupported, item.label)
		}
	}
	p.Cron = tree["cron"]
	if !tree["homedir"] {
		warn(p, "Home directory is missing. The archive may have been made with --skiphomedir.")
	}
}
