package jobs_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/riverqueue/river"

	"github.com/bookshop-app/bookshop/internal/api/handler"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/jobs"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// TestTaskResourceMatchesREST: the pushed payload is byte-identical to GET /tasks/{id}.
func TestTaskResourceMatchesREST(t *testing.T) {
	pool := postgres.TestPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `TRUNCATE river_job RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	client, err := jobs.NewInsertClient(pool)
	if err != nil {
		t.Fatal(err)
	}
	store := postgres.NewTaskStore(pool)
	p := jobs.NewProjection(pool, store, client)
	if _, err := p.Submit(ctx, "task-p", domain.TaskTypeLibraryScan, nil,
		jobs.ScanArgs{V: jobs.ScanArgsVersion, TaskID: "task-p"}, &river.InsertOpts{MaxAttempts: 1}); err != nil {
		t.Fatal(err)
	}
	if err := store.Start(ctx, "task-p"); err != nil {
		t.Fatal(err)
	}
	if err := store.Progress(ctx, "task-p", 2, 9, "x.epub"); err != nil {
		t.Fatal(err)
	}
	task, err := store.ByID(ctx, "task-p")
	if err != nil {
		t.Fatal(err)
	}

	r := chi.NewRouter()
	r.Get("/tasks/{id}", (&handler.Task{Tasks: store}).Get)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/tasks/task-p", nil))
	if rec.Code != 200 {
		t.Fatalf("GET: %d %s", rec.Code, rec.Body)
	}
	pushed, _ := json.Marshal(jobs.TaskResource(task))
	var a, b any
	_ = json.Unmarshal(pushed, &a)
	_ = json.Unmarshal(rec.Body.Bytes(), &b)
	aj, _ := json.Marshal(a)
	bj, _ := json.Marshal(b)
	if string(aj) != string(bj) {
		t.Fatalf("push != REST\npush: %s\nrest: %s", aj, bj)
	}
}
