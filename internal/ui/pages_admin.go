package ui

import (
	"fmt"
	"net/http"

	"github.com/lucasfth/company-brain/internal/acl"
	"github.com/lucasfth/company-brain/internal/store"
)

// adminPage renders a page for a signed-in admin or sends them to login.
func (u *UI) adminPage(w http.ResponseWriter, r *http.Request) (*store.Identity, string, bool) {
	id, csrf, err := u.sessionPrincipal(r)
	if err != nil || !id.Admin {
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return nil, "", false
	}
	return id, csrf, true
}

// overview renders the dashboard: counts, last Dreamer report, recent audit.
func (u *UI) overview(w http.ResponseWriter, r *http.Request) {
	id, csrf, ok := u.adminPage(w, r)
	if !ok {
		return
	}
	data, err := u.st.Overview(r.Context(), id)
	if err != nil {
		http.Error(w, "overview failed", http.StatusInternalServerError)
		return
	}
	u.render(w, http.StatusOK, "overview", pageData{ID: id, CSRF: csrf, Title: "Overview", Overview: data})
}

// usersGET serves GET /admin/users.
func (u *UI) usersGET(w http.ResponseWriter, r *http.Request) {
	id, csrf, ok := u.adminPage(w, r)
	if !ok {
		return
	}
	u.usersRender(w, r, id, csrf, nil)
}

// userForm handles POST /admin/users: create principals, add/remove members.
func (u *UI) userForm(w http.ResponseWriter, r *http.Request) {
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
	var verr error
	switch r.FormValue("action") {
	case "create":
		kind, name := r.FormValue("kind"), r.FormValue("name")
		admin := r.FormValue("admin") == "on"
		if kind != "user" && kind != "group" {
			verr = fmt.Errorf("kind must be user or group")
		} else if verr = u.st.CreatePrincipal(r.Context(), id, kind, name, admin); verr != nil {
			verr = fmt.Errorf("create %s %q: %w", kind, name, verr)
		}
	case "link":
		name := r.FormValue("user")
		issuer, subject := r.FormValue("issuer"), r.FormValue("subject")
		email := r.FormValue("email")
		if name == "" || issuer == "" || subject == "" {
			verr = fmt.Errorf("user, issuer and subject are required")
		} else {
			pid, err0 := u.st.PrincipalIDByName(r.Context(), id, name)
			if err0 != nil {
				verr = err0
			} else if verr = u.st.LinkOIDCIdentity(r.Context(), id, pid, issuer, subject, email); verr != nil {
				verr = fmt.Errorf("link %s: %w", name, verr)
			}
		}
	case "unlink":
		name := r.FormValue("principal")
		issuer, subject := r.FormValue("issuer"), r.FormValue("subject")
		if name == "" || issuer == "" || subject == "" {
			verr = fmt.Errorf("principal, issuer and subject are required")
		} else {
			pid, err0 := u.st.PrincipalIDByName(r.Context(), id, name)
			if err0 != nil {
				verr = err0
			} else if verr = u.st.UnlinkOIDCIdentity(r.Context(), id, pid, issuer, subject); verr != nil {
				verr = fmt.Errorf("unlink %s: %w", name, verr)
			}
		}
	case "add":
		if verr = u.st.AddMember(r.Context(), id, r.FormValue("group"), r.FormValue("member")); verr != nil {
			verr = fmt.Errorf("add member: %w", verr)
		}
	case "remove":
		if verr = u.st.RemoveMember(r.Context(), id, r.FormValue("group"), r.FormValue("member")); verr != nil {
			verr = fmt.Errorf("remove member: %w", verr)
		}
	default:
		verr = fmt.Errorf("unknown action %q", r.FormValue("action"))
	}
	u.usersRender(w, r, id, csrf, verr)
}

// usersRender renders the users page, reloading live data.
func (u *UI) usersRender(w http.ResponseWriter, r *http.Request, id *store.Identity, csrf string, verr error) {
	users, groups, err := u.st.UsersAndGroups(r.Context(), id)
	if err != nil {
		http.Error(w, "users failed", http.StatusInternalServerError)
		return
	}
	d := pageData{ID: id, CSRF: csrf, Title: "Users & groups", Users: users, Groups: groups}
	status := http.StatusOK
	if verr != nil {
		d.Err = verr.Error()
		status = http.StatusUnprocessableEntity
	}
	u.render(w, status, "users", d)
}

// foldersGET serves GET /admin/folders.
func (u *UI) foldersPage(w http.ResponseWriter, r *http.Request) {
	id, csrf, ok := u.adminPage(w, r)
	if !ok {
		return
	}
	u.foldersRender(w, r, id, csrf, nil)
}

// folderForm handles POST /admin/folders: set a folder or a grant.
func (u *UI) folderForm(w http.ResponseWriter, r *http.Request) {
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
	var verr error
	switch r.FormValue("action") {
	case "folder":
		sealed := r.FormValue("sealed") == "on"
		if verr = u.st.SetFolder(r.Context(), id, r.FormValue("path"), sealed, r.FormValue("description")); verr != nil {
			verr = fmt.Errorf("set folder: %w", verr)
		}
	case "grant":
		level, perr := acl.ParseLevel(r.FormValue("level"))
		folder, newFolder := r.FormValue("folder"), r.FormValue("new_folder")
		// The form lets an admin pick an existing folder or type a new path.
		if newFolder != "" {
			if folder != "" {
				verr = fmt.Errorf("choose an existing folder or a new path, not both")
			} else {
				folder = newFolder
			}
		}
		if verr == nil && folder == "" {
			verr = fmt.Errorf("choose a folder")
		}
		if perr != nil {
			verr = perr
		} else {
			// The folder tree shows grants per folder; a grant on a missing
			// folder row would be invisible, so the row is created first.
			if folder != "" {
				// A grant on a folder with no row yet would be invisible in the
				// tree, which lists folders. Create the row only when missing;
				// existing folders keep their sealed flag and description.
				sealed, desc, found, ferr := u.folderState(r, id, folder)
				if ferr != nil {
					verr = ferr
				} else if !found {
					if ferr = u.st.SetFolder(r.Context(), id, folder, false, ""); ferr != nil {
						verr = fmt.Errorf("set folder: %w", ferr)
					}
				}
				_ = sealed
				_ = desc
			}
			if verr == nil {
				if verr = u.st.SetGrant(r.Context(), id, r.FormValue("subject"), folder, level); verr != nil {
					verr = fmt.Errorf("set grant: %w", verr)
				}
			}
		}
	default:
		verr = fmt.Errorf("unknown action %q", r.FormValue("action"))
	}
	u.foldersRender(w, r, id, csrf, verr)
}

// folderState returns the stored sealed flag and description of a folder.
// found is false when the folder has no row yet.
func (u *UI) folderState(r *http.Request, id *store.Identity, folder string) (sealed bool, desc string, found bool, err error) {
	folders, _, err := u.st.FoldersAndGrants(r.Context(), id)
	if err != nil {
		return false, "", false, fmt.Errorf("read folders: %w", err)
	}
	for _, f := range folders {
		if f.Path == folder {
			return f.Sealed, f.Description, true, nil
		}
	}
	return false, "", false, nil
}

// foldersRender renders the folder page, reloading live data.
func (u *UI) foldersRender(w http.ResponseWriter, r *http.Request, id *store.Identity, csrf string, verr error) {
	folders, grants, err := u.st.FoldersAndGrants(r.Context(), id)
	if err != nil {
		http.Error(w, "folders failed", http.StatusInternalServerError)
		return
	}
	users, _, uerr := u.st.UsersAndGroups(r.Context(), id)
	if uerr != nil {
		http.Error(w, "users failed", http.StatusInternalServerError)
		return
	}
	d := pageData{ID: id, CSRF: csrf, Title: "Folders", Folders: folders, Grants: grants, Users: users}
	status := http.StatusOK
	if verr != nil {
		d.Err = verr.Error()
		status = http.StatusUnprocessableEntity
	}
	u.render(w, status, "folders", d)
}
