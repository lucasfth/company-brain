package ui

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/lucasfth/company-brain/internal/store"
)

// settingsPage serves GET /admin/settings.
func (u *UI) settingsPage(w http.ResponseWriter, r *http.Request) {
	id, csrf, ok := u.adminPage(w, r)
	if !ok {
		return
	}
	u.settingsRender(w, r, id, csrf, "")
}

// settingForm handles POST /admin/settings: one integer key or the prompt.
func (u *UI) settingForm(w http.ResponseWriter, r *http.Request) {
	id, csrf, ok := u.adminPage(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	if !u.csrfOK(r, csrf) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	var verr string
	switch r.FormValue("action") {
	case "setting":
		key := r.FormValue("key")
		n, cerr := strconv.Atoi(r.FormValue("value"))
		if cerr != nil {
			verr = fmt.Sprintf("%s: value must be a number", key)
			break
		}
		if serr := u.st.SetSetting(r.Context(), id, key, n); serr != nil {
			verr = fmt.Sprintf("set %s: %v", key, serr)
		}
	case "company_prompt":
		if serr := u.st.SetCompanyPrompt(r.Context(), id, r.FormValue("company_prompt")); serr != nil {
			verr = fmt.Sprintf("set company prompt: %v", serr)
		}
	default:
		verr = fmt.Sprintf("unknown action %q", r.FormValue("action"))
	}
	u.settingsRender(w, r, id, csrf, verr)
}

// settingsRender reloads settings and renders the page.
func (u *UI) settingsRender(w http.ResponseWriter, r *http.Request, id *store.Identity, csrf string, verr string) {
	settings, err := u.st.Settings(r.Context(), id)
	if err != nil {
		http.Error(w, "settings failed", http.StatusInternalServerError)
		return
	}
	d := pageData{ID: id, CSRF: csrf, Title: "Settings", Settings: settings, Err: verr}
	status := http.StatusOK
	if verr != "" {
		status = http.StatusUnprocessableEntity
	}
	u.render(w, status, "settings", d)
}
