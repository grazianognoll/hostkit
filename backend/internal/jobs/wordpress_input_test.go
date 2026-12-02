package jobs

import "testing"

func TestWordPressInputRejectsControlAndFlagSyntax(t *testing.T) {
	input := WordPressInput{
		Title: `Summer's blog "$ news"`, AdminUser: "site-admin", AdminEmail: "owner+blog@example.test", Locale: "fr_FR",
	}
	if err := input.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []func(*WordPressInput){
		func(v *WordPressInput) { v.Title = "\nInjected" },
		func(v *WordPressInput) { v.Title = "  " },
		func(v *WordPressInput) { v.AdminUser = "--flag" },
		func(v *WordPressInput) { v.AdminUser = "user;rm" },
		func(v *WordPressInput) { v.AdminEmail = "Name <owner@example.test>" },
		func(v *WordPressInput) { v.AdminEmail = "owner@example.test\r\nBcc: other@example.test" },
		func(v *WordPressInput) { v.AdminEmail = "owner@localhost" },
		func(v *WordPressInput) { v.Locale = "../downloads" },
	} {
		bad := input
		edit(&bad)
		if err := bad.Validate(); err == nil {
			t.Errorf("accepted invalid WordPress fields: %+v", bad)
		}
	}
}

func TestWordPressPHPSettingsUseUsableMemoryWithinPlan(t *testing.T) {
	settings := map[string]string{"extensions": "redis", "date.timezone": "UTC"}
	if err := WordPressPHPSettings(settings, 256, 64); err != nil {
		t.Fatal(err)
	}
	if settings["memory_limit"] != "64M" || settings["pm.max_children"] != "2" ||
		settings["extensions"] != "redis,mysqli,gd,intl,zip,exif,opcache" || settings["date.timezone"] != "UTC" {
		t.Fatalf("unexpected PHP settings: %v", settings)
	}
	if err := WordPressPHPSettings(map[string]string{}, 96, 64); err == nil {
		t.Fatal("accepted an insufficient plan allocation")
	}
	if err := WordPressPHPSettings(map[string]string{"pm.max_children": "4"}, 256, 64); err == nil {
		t.Fatal("accepted a custom worker count outside the PHP budget")
	}
}
