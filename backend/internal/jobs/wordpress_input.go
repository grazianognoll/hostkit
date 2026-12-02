package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const WordPressInstallAction = "wordpress_install"
const WordPressVersion = "7.1.5"

type WordPressInput struct {
	Title            string `json:"title"`
	AdminUser        string `json:"admin_user"`
	AdminEmail       string `json:"admin_email"`
	Locale           string `json:"locale,omitempty"`
	ConfirmOverwrite bool   `json:"confirm_overwrite,omitempty"`
}

var wpUser = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.@-]{0,59}$`)
var wpEmail = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9.!#$%&'*+/=?^_`{|}~-]*@[a-zA-Z0-9.-]+\\.[a-zA-Z]{2,63}$")
var wpLocale = regexp.MustCompile(`^[a-z]{2,3}(_[A-Z]{2})?(_[a-z]{2,12})?$`)
var WordPressExtensions = strings.Fields("mysqli gd intl zip exif opcache")

func (v WordPressInput) Validate() error {
	if !utf8.ValidString(v.Title) || strings.TrimSpace(v.Title) == "" || len(v.Title) > 240 || strings.ContainsFunc(v.Title, unicode.IsControl) {
		return errors.New("enter a site title between 1 and 240 bytes without control characters")
	}
	if !wpUser.MatchString(v.AdminUser) {
		return errors.New("enter a WordPress administrator username using letters, numbers, and ._@-")
	}
	address, err := mail.ParseAddress(v.AdminEmail)
	if err != nil || address.Address != v.AdminEmail || len(v.AdminEmail) > 100 || !wpEmail.MatchString(v.AdminEmail) {
		return errors.New("enter a valid administrator email address")
	}
	if v.Locale != "" && !wpLocale.MatchString(v.Locale) {
		return errors.New("enter a WordPress locale such as en_US")
	}
	return nil
}

func WordPressPHPSettings(settings map[string]string, memory, pids int) error {
	extensions := strings.FieldsFunc(settings["extensions"], func(r rune) bool { return r == ',' })
	for _, extension := range WordPressExtensions {
		if !slices.Contains(extensions, extension) {
			extensions = append(extensions, extension)
		}
	}
	settings["extensions"] = strings.Join(extensions, ",")
	// A default PHP pool can allocate only 32 MiB to each child at a 256 MiB
	// service cap. WordPress needs a larger per-request limit to load core.
	const minimumMemory = 64
	requestMemory, _ := strconv.Atoi(strings.TrimSuffix(settings["memory_limit"], "M"))
	requestMemory = max(minimumMemory, requestMemory)
	settings["memory_limit"] = strconv.Itoa(requestMemory) + "M"
	if _, explicit := settings["pm.max_children"]; !explicit {
		available := memory / 2
		if settings["opcache.enable"] == "on" {
			cache, err := strconv.Atoi(settings["opcache.memory_consumption"])
			if err != nil {
				cache = 32
			}
			available -= cache
		}
		settings["pm.max_children"] = strconv.Itoa(max(1, min(4, available/requestMemory)))
	}
	if err := repository.ValidatePHP(settings, memory, pids); err != nil {
		return fmt.Errorf("WordPress PHP settings need at least 64 MiB per worker within the site runtime budget: %w", err)
	}
	return nil
}

func WordPressSitePHPSettings(ctx context.Context, store repository.Store, site repository.Site) (string, error) {
	_, raw, err := store.Sites().PHPSettings(ctx, site.TenantID, site.ID)
	if err != nil {
		return "", err
	}
	var settings map[string]string
	if err := json.Unmarshal([]byte(raw), &settings); err != nil {
		return "", err
	}
	if settings == nil {
		settings = make(map[string]string)
	}
	memory, pids, err := repository.PHPBudget(ctx, store, site.TenantID)
	if err != nil {
		return "", err
	}
	if err := WordPressPHPSettings(settings, memory, pids); err != nil {
		return "", err
	}
	body, err := json.Marshal(settings)
	return string(body), err
}
