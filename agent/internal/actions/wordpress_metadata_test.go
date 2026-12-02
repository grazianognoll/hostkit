package actions

import "testing"

func TestWordPressUpdateCount(t *testing.T) {
	for _, test := range []struct {
		input string
		want  int
		valid bool
	}{
		{`[]`, 0, true},
		{`[{"name":"akismet","update":"available"}]`, 1, true},
		{`[{"update":"none"}]`, 0, false},
		{`[null]`, 0, false},
		{`null`, 0, false},
		{`warning: []`, 0, false},
	} {
		count, err := wordpressUpdateCount([]byte(test.input))
		if count != test.want || (err == nil) != test.valid {
			t.Fatalf("count %s = %d, %v", test.input, count, err)
		}
	}
}
