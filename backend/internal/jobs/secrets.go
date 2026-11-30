package jobs

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const redacted = "[redacted]"

var sensitiveKey = regexp.MustCompile("(?i)pass|secret|token|key")

func (p *JobPayload) SealSecrets(box *secretbox.Box, tenantID *int64) error {
	input, found, err := transformSecrets(p.Input, func(value any, path string) (any, error) {
		raw, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		return box.Seal(raw, p.secretAAD(tenantID, path))
	})
	if err == nil && found {
		p.Input = input
		p.SealedSecrets = true
	}
	return err
}

func (p JobPayload) openSecrets(box *secretbox.Box, tenantID *int64) (json.RawMessage, bool, error) {
	return transformSecrets(p.Input, func(value any, path string) (any, error) {
		envelope, ok := value.(string)
		if !p.SealedSecrets || !ok {
			return nil, errors.New("unsealed job secret")
		}
		raw, err := box.Open(envelope, p.secretAAD(tenantID, path))
		return json.RawMessage(raw), err
	})
}

func (p JobPayload) secretAAD(tenantID *int64, path string) []byte {
	// IDs are assigned by the database on insert, so bind to the action,
	// tenant and field path, all of which are available before insertion.
	aad, _ := json.Marshal([]any{p.Action, tenantID, path})
	return aad
}

func redactPayload(payload string) (scrubbed string, sensitive, changed bool) {
	raw, found, err := transformSecrets([]byte(payload), func(value any, _ string) (any, error) {
		changed = changed || value != redacted
		return redacted, nil
	})
	if err != nil {
		return `"[redacted]"`, true, true
	}
	return string(raw), found, changed
}

func RedactJob(job repository.Job) repository.Job {
	payload, sensitive, _ := redactPayload(job.Payload)
	job.Payload = payload
	if sensitive && job.Error != nil {
		message := redacted
		job.Error = &message
	}
	return job
}

var auditSensitiveKey = regexp.MustCompile("(?i)pass|secret|token|key|credential|authorization|cookie|recovery.?code|otp")

func RedactAuditDetails(details string) string {
	if !strings.HasPrefix(strings.TrimSpace(details), "{") {
		return "{}"
	}
	raw, _, err := transformFields([]byte(details), auditSensitiveKey, func(any, string) (any, error) {
		return redacted, nil
	})
	if err != nil {
		return "{}"
	}
	return string(raw)
}

func transformSecrets(raw json.RawMessage, replace func(any, string) (any, error)) (json.RawMessage, bool, error) {
	return transformFields(raw, sensitiveKey, replace)
}

func transformFields(raw json.RawMessage, field *regexp.Regexp, replace func(any, string) (any, error)) (json.RawMessage, bool, error) {
	if !json.Valid(raw) {
		return nil, false, errors.New("invalid job JSON")
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, false, errors.New("invalid job JSON")
	}
	found := false
	var walk func(any, string) error
	walk = func(node any, path string) error {
		switch node := node.(type) {
		case map[string]any:
			for key, child := range node {
				childPath := path + "[" + strconv.Quote(key) + "]"
				if field.MatchString(key) {
					found = true
					replacement, err := replace(child, childPath)
					if err != nil {
						return err
					}
					node[key] = replacement
				} else if err := walk(child, childPath); err != nil {
					return err
				}
			}
		case []any:
			for index, child := range node {
				if err := walk(child, path+"["+strconv.Itoa(index)+"]"); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(value, ""); err != nil {
		return nil, found, err
	}
	if !found {
		return raw, false, nil
	}
	result, err := json.Marshal(value)
	return result, true, err
}
