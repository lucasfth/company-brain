package ui

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/lucasfth/company-brain/internal/store"
)

func TestSettingsFormShape(t *testing.T) {
	u, err := New(nil, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	d := pageData{ID: &store.Identity{Name: "a", Admin: true}, CSRF: "c", Title: "Settings"}
	for _, k := range []string{"archive_after_days", "dream_hour"} {
		d.Settings = append(d.Settings, store.SettingRow{Key: k, Value: "1"})
	}
	d.Settings = append(d.Settings, store.SettingRow{Key: "company_prompt", Value: "x", IsString: true})
	var buf bytes.Buffer
	if err := u.tmpl.ExecuteTemplate(&buf, "settings", d); err != nil {
		t.Fatal(err)
	}
	h := buf.String()
	if n := strings.Count(h, `name="key"`); n != 2 {
		t.Errorf("key inputs: %d, want 2", n)
	}
	if n := strings.Count(h, `name="value"`); n != 2 {
		t.Errorf("value inputs: %d, want 2", n)
	}
	if n := strings.Count(h, "<form"); n != 4 { // 2 settings + prompt + sign-out
		t.Errorf("forms: %d, want 3", n)
	}
	_ = time.Now
}
