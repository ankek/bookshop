package api_test

// T017 (red until T018): permissions (FR-033) and per-user isolation (A22) of
// the duplicate mutations.

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// TestDuplicatesPermissions: every mutation needs admin or CAN_MANAGE_LIBRARY
// plus assignment to the library. A user without the permission, a manager not
// assigned, and a manager assigned to another library all get 403 FORBIDDEN
// and nothing changes; an assigned manager succeeds.
func TestDuplicatesPermissions(t *testing.T) {
	d := newDupSeed(t)
	keeper, c1 := d.pair("Perm Book", "Perm Author")
	c2 := d.add(dupBook{title: "Perm Book", authors: dupAuthors("Perm Author")})
	hiddenK, hiddenC := d.pair("Perm Hidden", "Hidden Author")
	d.hide(hiddenK, hiddenC)

	other, err := postgres.NewLibraryStore(d.s.pool).Create(context.Background(), postgres.CreateLibraryParams{
		Name: "Elsewhere", Paths: []string{"/elsewhere"}, OrganizationMode: domain.ModeAutoDetect,
	})
	if err != nil {
		t.Fatal(err)
	}
	d.s.addMember("plain-reader", map[string]bool{"CAN_DOWNLOAD": true}, d.lib)
	d.s.addMember("unassigned-mgr", map[string]bool{"CAN_MANAGE_LIBRARY": true})
	d.s.addMember("elsewhere-mgr", map[string]bool{"CAN_MANAGE_LIBRARY": true}, other)
	d.s.addMember("lib-mgr", map[string]bool{"CAN_MANAGE_LIBRARY": true}, d.lib)

	type call struct {
		name, method, path string
		body               any
	}
	lib := fmt.Sprintf("/api/v1/libraries/%d/duplicates/", d.lib)
	calls := []call{
		{"hide", http.MethodPost, lib + "hide", d.hideReq(dupHideGroup{KeeperID: keeper, BookIDs: []int64{c1}})},
		{"keeper", http.MethodPost, keeperPath(hiddenC), nil},
		{"unhide", http.MethodPost, lib + "unhide", d.idsReq(hiddenC)},
		{"dismiss", http.MethodPost, lib + "dismiss", d.idsReq(keeper, c2)},
		{"undismiss", http.MethodPost, lib + "undismiss", d.idsReq(keeper, c2)},
	}
	for _, user := range []string{"plain-reader", "unassigned-mgr", "elsewhere-mgr"} {
		d.asUser(user, func() {
			for _, c := range calls {
				rec := d.s.do(c.method, c.path, c.body)
				if rec.Code != http.StatusForbidden {
					t.Errorf("%s as %s = %d, want 403: %s", c.name, user, rec.Code, rec.Body)
					continue
				}
				if code := d.s.raw(rec)["code"]; code != "FORBIDDEN" {
					t.Errorf("%s as %s: code = %v, want FORBIDDEN", c.name, user, code)
				}
			}
		})
	}

	// Nothing changed.
	d.requireVisible(keeper, c1, c2, hiddenK)
	d.requireHiddenUnder(hiddenK, hiddenC)
	if n := d.pairCount(); n != 0 {
		t.Errorf("forbidden callers left %d dismissal rows, want 0", n)
	}
	for _, a := range []string{auditlog.ActionBookDuplicateHide, auditlog.ActionBookDuplicateUnhide,
		auditlog.ActionBookDuplicateKeeperChange, auditlog.ActionBookDuplicateDismiss} {
		if n := len(d.s.auditRows(a)); n != 0 {
			t.Errorf("forbidden callers left %d %s audit rows, want 0", n, a)
		}
	}

	// The assigned manager may do all of it.
	d.asUser("lib-mgr", func() {
		for _, c := range calls {
			if rec := d.s.do(c.method, c.path, c.body); rec.Code != http.StatusOK {
				t.Errorf("%s as the assigned manager = %d, want 200: %s", c.name, rec.Code, rec.Body)
			}
		}
	})
}

// TestDuplicatesNoUserIdentifiersInPayload (A22, constitution IV): the reading
// status of a hidden copy is exposed only as an aggregate count on the
// manager-only endpoints. No mutation response, list response or push frame
// names a user or carries a user id.
func TestDuplicatesNoUserIdentifiersInPayload(t *testing.T) {
	d := newDupSeed(t)
	keeper, copyID := d.pair("Isolation Book", "Isolation Author")
	alice := d.s.addMember("alice-isolated", map[string]bool{"CAN_DOWNLOAD": true}, d.lib)
	bob := d.s.addMember("bob-isolated", map[string]bool{"CAN_DOWNLOAD": true}, d.lib)
	d.setReadStatus(alice, copyID, "READ")
	d.setReadStatus(bob, copyID, "READING")
	sock := dialDupSocket(t, d.s)

	var bodies []string
	collect := func(rec interface{ String() string }) { bodies = append(bodies, rec.String()) }

	hide := d.s.expect(d.post("hide", d.hideReq(dupHideGroup{KeeperID: keeper, BookIDs: []int64{copyID}})), http.StatusOK)
	collect(hide.Body)
	hidden := d.s.expect(d.s.do(http.MethodGet,
		fmt.Sprintf("/api/v1/libraries/%d/duplicates?view=hidden", d.lib), nil), http.StatusOK)
	collect(hidden.Body)

	g := dupItems(t, d.s.raw(hidden))[0]
	if n := dupMember(t, g, copyID)["readStatusCount"]; n != float64(2) {
		t.Errorf("hidden copy readStatusCount = %v, want 2 (aggregate, FR-039)", n)
	}

	unhide := d.s.expect(d.post("unhide", d.idsReq(copyID)), http.StatusOK)
	collect(unhide.Body)
	d.postOK("hide", d.hideReq(dupHideGroup{KeeperID: keeper, BookIDs: []int64{copyID}}))
	swap := d.s.expect(d.s.do(http.MethodPost, keeperPath(copyID), nil), http.StatusOK)
	collect(swap.Body)
	dismiss := d.s.expect(d.post("dismiss", d.idsReq(keeper, copyID)), http.StatusOK)
	collect(dismiss.Body)

	// Frames: wait for the health frame of the last mutations so every earlier
	// frame has been delivered, then scan them all.
	sock.await("books-remove", func(map[string]any) bool { return true })
	sock.await("library-health", func(map[string]any) bool { return true })
	sock.mu.Lock()
	for _, f := range sock.frames {
		bodies = append(bodies, string(f.Payload))
	}
	sock.mu.Unlock()

	for _, b := range bodies {
		for _, banned := range []string{"alice-isolated", "bob-isolated", `"userId"`, `"userIds"`, `"users"`, `"username"`} {
			if strings.Contains(b, banned) {
				t.Errorf("payload leaks %s: %.300s", banned, b)
			}
		}
	}
	if !slices.ContainsFunc(bodies, func(b string) bool { return strings.Contains(b, "hiddenIds") }) {
		t.Error("no hide result among the inspected bodies")
	}
}
