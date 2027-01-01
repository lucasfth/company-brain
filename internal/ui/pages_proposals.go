package ui

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/lucasfth/company-brain/internal/store"
)

// proposalsPage serves GET /admin/proposals; ?view=ID shows one diff.
func (u *UI) proposalsPage(w http.ResponseWriter, r *http.Request) {
	id, csrf, ok := u.adminPage(w, r)
	if !ok {
		return
	}
	if vid := r.URL.Query().Get("view"); vid != "" {
		pid, cerr := strconv.ParseInt(vid, 10, 64)
		if cerr != nil {
			u.proposalsRender(w, r, id, csrf, "bad proposal id")
			return
		}
		view, verr := u.st.ProposalWithCurrent(r.Context(), id, pid)
		if verr != nil {
			u.proposalsRender(w, r, id, csrf, fmt.Sprintf("view proposal: %v", verr))
			return
		}
		u.render(w, http.StatusOK, "proposal_view", pageData{
			ID: id, CSRF: csrf, Title: "Proposals", View: &view,
			DiffRows: lineDiff(view.Current, view.Proposal.Content),
		})
		return
	}
	u.proposalsRender(w, r, id, csrf, "")
}

// proposalForm handles POST /admin/proposals: view, accept or reject.
func (u *UI) proposalForm(w http.ResponseWriter, r *http.Request) {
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
	pid, cerr := strconv.ParseInt(r.FormValue("proposal_id"), 10, 64)
	var verr string
	switch r.FormValue("action") {
	case "accept", "reject", "release":
		if cerr != nil {
			verr = "bad proposal id"
			break
		}
		var derr error
		if r.FormValue("action") == "release" {
			_, derr = u.st.ReleasePromotion(r.Context(), id, pid)
		} else {
			_, derr = u.st.Decide(r.Context(), id, pid, r.FormValue("action") == "accept", r.FormValue("note"))
		}
		if derr != nil {
			verr = fmt.Sprintf("%s proposal: %v", r.FormValue("action"), derr)
		}
	default:
		verr = fmt.Sprintf("unknown action %q", r.FormValue("action"))
	}
	u.proposalsRender(w, r, id, csrf, verr)
}

// proposalsRender reloads proposals and renders the list page.
func (u *UI) proposalsRender(w http.ResponseWriter, r *http.Request, id *store.Identity, csrf string, verr string) {
	proposals, err := u.st.Proposals(r.Context(), id, true)
	if err != nil {
		http.Error(w, "proposals failed", http.StatusInternalServerError)
		return
	}
	d := pageData{ID: id, CSRF: csrf, Title: "Proposals", Proposals: proposals, Err: verr}
	status := http.StatusOK
	if verr != "" {
		status = http.StatusUnprocessableEntity
	}
	u.render(w, status, "proposals", d)
}
