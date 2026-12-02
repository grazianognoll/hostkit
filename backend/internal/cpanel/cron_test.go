package cpanel

import (
	"strings"
	"testing"
	"time"
)

func TestConvertCrontab(t *testing.T) {
	raw := []byte(`# ignored
MAILTO=operator@example.org
PATH=/bin
@reboot php /home/example/public_html/reboot.php
* * * * * * php /home/example/public_html/seconds.php
@every 5s node app.js
@daily /usr/bin/php /home/example/public_html/task.php
0 10 * * * node /home/example/other/task.js
@daily php /home/foreign/public_html/private.php
@daily php /home/example/public_html/../private.php
@daily php /home/example/public_html_nested/private.php
@daily php /home/example/public_html/task.php; echo bad
@daily php /home/example/public_html/another.php`)
	jobs, report := ConvertCrontab(raw, "example", map[string]int64{"public_html": 1, "other": 2}, time.Now(), 2)
	if len(jobs) != 2 || jobs[0].SiteID != 1 || jobs[0].Command != "php /srv/site/task.php" ||
		jobs[1].SiteID != 2 || jobs[1].Command != "node /srv/site/task.js" || jobs[0].NextAt <= time.Now().Unix() {
		t.Fatalf("unexpected cron inventory: %#v", jobs)
	}
	messages := strings.Join(report, "\n")
	if !strings.Contains(messages, "2 disabled jobs created, 10 entries skipped") ||
		!strings.Contains(messages, "limit reached") || strings.Contains(messages, "private.php") || strings.Contains(messages, "operator@example.org") {
		t.Fatalf("invalid redacted report: %s", messages)
	}
}
