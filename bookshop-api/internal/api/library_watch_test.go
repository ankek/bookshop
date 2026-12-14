package api_test

import (
	"fmt"
	"maps"
	"net/http"
	"testing"
)

func libBody(extra map[string]any) map[string]any {
	b := map[string]any{
		"name": "Watched", "paths": []string{"."},
		"organizationMode": "AUTO_DETECT",
		"allowedFormats":   []string{"EPUB", "PDF", "CBX"},
		"formatPriority":   []string{"EPUB", "PDF"},
		"watch":            false, "fileNamingPattern": nil,
	}
	maps.Copy(b, extra)
	return b
}

func TestLibraryCreateWatchDefaults(t *testing.T) {
	s := newServer(t).asAdmin()
	got := s.raw(s.expect(s.do(http.MethodPost, "/api/v1/libraries", libBody(nil)), http.StatusCreated))
	if got["watch"] != false || got["watchMode"] != "AUTO" || got["pollIntervalSeconds"] != float64(300) {
		t.Errorf("defaults = watch %v mode %v interval %v", got["watch"], got["watchMode"], got["pollIntervalSeconds"])
	}
}

func TestLibraryCreateWithPoll(t *testing.T) {
	s := newServer(t).asAdmin()
	rec := s.expect(s.do(http.MethodPost, "/api/v1/libraries",
		libBody(map[string]any{"watch": true, "watchMode": "POLL", "pollIntervalSeconds": 120})), http.StatusCreated)
	got := s.raw(rec)
	if got["watch"] != true || got["watchMode"] != "POLL" || got["pollIntervalSeconds"] != float64(120) {
		t.Errorf("created = %v", got)
	}
	id := int64(got["id"].(float64))
	read := s.raw(s.expect(s.do(http.MethodGet, fmt.Sprintf("/api/v1/libraries/%d", id), nil), http.StatusOK))
	if read["watchMode"] != "POLL" || read["pollIntervalSeconds"] != float64(120) {
		t.Errorf("read = %v", read)
	}
}

func TestLibraryUpdateWatchPartial(t *testing.T) {
	s := newServer(t).asAdmin()
	id := s.createLibrary("Fiction")
	path := fmt.Sprintf("/api/v1/libraries/%d", id)

	got := s.raw(s.expect(s.do(http.MethodPut, path, map[string]any{"watchMode": "POLL"}), http.StatusOK))
	if got["watchMode"] != "POLL" || got["pollIntervalSeconds"] != float64(300) {
		t.Errorf("after mode update = %v", got)
	}
	got = s.raw(s.expect(s.do(http.MethodPut, path, map[string]any{"pollIntervalSeconds": 90}), http.StatusOK))
	if got["watchMode"] != "POLL" || got["pollIntervalSeconds"] != float64(90) || got["name"] != "Fiction" {
		t.Errorf("after interval update = %v", got)
	}
	got = s.raw(s.expect(s.do(http.MethodPut, path, map[string]any{"name": "Renamed"}), http.StatusOK))
	if got["watchMode"] != "POLL" || got["pollIntervalSeconds"] != float64(90) {
		t.Errorf("unrelated update changed watch fields: %v", got)
	}
}

func TestLibraryWatchValidation(t *testing.T) {
	s := newServer(t).asAdmin()
	id := s.createLibrary("Fiction")
	path := fmt.Sprintf("/api/v1/libraries/%d", id)

	for name, body := range map[string]map[string]any{
		"bad mode":      {"watchMode": "SOMETIMES"},
		"lowercase":     {"watchMode": "poll"},
		"interval 59":   {"pollIntervalSeconds": 59},
		"interval zero": {"pollIntervalSeconds": 0},
		"negative":      {"pollIntervalSeconds": -1},
	} {
		t.Run("update "+name, func(t *testing.T) {
			got := s.raw(s.expect(s.do(http.MethodPut, path, body), http.StatusBadRequest))
			if got["code"] != "VALIDATION_FAILED" || got["details"] == nil {
				t.Errorf("response = %v", got)
			}
		})
		t.Run("create "+name, func(t *testing.T) {
			got := s.raw(s.expect(s.do(http.MethodPost, "/api/v1/libraries", libBody(body)), http.StatusBadRequest))
			if got["code"] != "VALIDATION_FAILED" || got["details"] == nil {
				t.Errorf("response = %v", got)
			}
		})
	}

	got := s.raw(s.expect(s.do(http.MethodPut, path, map[string]any{"pollIntervalSeconds": 60}), http.StatusOK))
	if got["pollIntervalSeconds"] != float64(60) {
		t.Errorf("interval 60 = %v", got)
	}
	s.expect(s.do(http.MethodPut, path, map[string]any{"pollIntervalSeconds": "fast"}), http.StatusBadRequest)
}

func TestLibraryListIncludesWatchFields(t *testing.T) {
	s := newServer(t).asAdmin()
	s.createLibrary("Fiction")
	rec := s.do(http.MethodGet, "/api/v1/libraries", nil)
	var libs []map[string]any
	s.decode(rec, &libs)
	if len(libs) == 0 {
		t.Fatal("no libraries listed")
	}
	for _, l := range libs {
		if l["watchMode"] != "AUTO" || l["pollIntervalSeconds"] != float64(300) {
			t.Errorf("list entry = %v", l)
		}
	}
}

func TestLibraryWatchWriteRequiresPermission(t *testing.T) {
	s := newServer(t).asAdmin()
	id := s.createLibrary("Fiction")
	s.expect(s.do(http.MethodPost, "/api/v1/users", map[string]any{
		"username": "reader", "password": "readerpassword", "email": nil,
		"admin": false, "permissions": map[string]bool{}, "libraryIds": []int64{id},
	}), http.StatusNoContent)
	s.login("reader", "readerpassword")
	s.expect(s.do(http.MethodPut, fmt.Sprintf("/api/v1/libraries/%d", id),
		map[string]any{"watchMode": "POLL"}), http.StatusForbidden)
}
