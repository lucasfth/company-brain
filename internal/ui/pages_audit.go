package ui

import (
	"net/http"
	"strconv"
)

// auditPage serves GET or POST /admin/audit with filters and paging.
func (u *UI) auditPage(w http.ResponseWriter, r *http.Request) {
	id, csrf, ok := u.adminPage(w, r)
	if !ok {
		return
	}
	if r.Method == http.MethodPost {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		if !u.csrfOK(r, csrf) {
			http.Error(w, "invalid CSRF token", http.StatusForbidden)
			return
		}
	}
	who, action := r.FormValue("who"), r.FormValue("action_filter")
	page := 1
	if p := r.FormValue("page"); p != "" {
		n, err := strconv.Atoi(p)
		if err == nil && n > 0 {
			page = n
		}
	}
	ap, err := u.st.AuditList(r.Context(), id, who, action, page)
	if err != nil {
		http.Error(w, "audit failed", http.StatusInternalServerError)
		return
	}
	u.render(w, http.StatusOK, "audit", pageData{
		ID: id, CSRF: csrf, Title: "Audit", Audit: ap, AuditWho: who, AuditAction: action,
	})
}
