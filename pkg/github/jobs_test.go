package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClient_ListQueuedJobs(t *testing.T) {
	runsJSON := `{
		"total_count": 2,
		"workflow_runs": [
			{"id": 101, "name": "CI", "head_branch": "main", "status": "queued", "run_attempt": 1, "created_at": "2026-10-05T09:00:00Z"},
			{"id": 102, "name": "Deploy", "head_branch": "feat", "status": "queued", "run_attempt": 2, "created_at": "2026-10-05T09:05:00Z"}
		]
	}`

	jobsRun101JSON := `{
		"total_count": 2,
		"jobs": [
			{"id": 201, "run_id": 101, "name": "build", "status": "queued", "created_at": "2026-10-05T09:00:10Z", "labels": ["ubuntu-latest"]},
			{"id": 202, "run_id": 101, "name": "lint", "status": "in_progress", "created_at": "2026-10-05T09:00:15Z", "labels": ["ubuntu-latest"]}
		]
	}`

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/runs/101/jobs") {
			_, _ = w.Write([]byte(jobsRun101JSON))
			return
		}
		if strings.Contains(r.URL.Path, "/runs/102/jobs") {
			// Simulate sub-request error
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message": "internal server error"}`))
			return
		}
		if strings.Contains(r.URL.Path, "/runs") {
			_, _ = w.Write([]byte(runsJSON))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ts.Close()

	client := NewClient("test-token", ts.URL, nil)
	jobs, err := client.ListQueuedJobs(context.Background(), "owner/repo")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(jobs) != 1 {
		t.Fatalf("expected 1 queued job (id 201), got %d", len(jobs))
	}
	if jobs[0].ID != 201 || jobs[0].Repo != "owner/repo" {
		t.Fatalf("unexpected job details: %+v", jobs[0])
	}
}

func TestClient_ListQueuedJobs_RunFetchError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message": "bad credentials"}`))
	}))
	defer ts.Close()

	client := NewClient("bad-token", ts.URL, nil)
	_, err := client.ListQueuedJobs(context.Background(), "owner/repo")
	if err == nil {
		t.Fatal("expected error on 401 unauthorized")
	}
}

func TestClient_GetWorkflowRunAndJob(t *testing.T) {
	runJSON := `{
		"id": 101,
		"name": "CI",
		"head_branch": "main",
		"status": "completed",
		"conclusion": "success"
	}`

	jobJSON := `{
		"id": 201,
		"run_id": 101,
		"name": "build",
		"status": "completed",
		"conclusion": "success"
	}`

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/repos/owner/repo/actions/runs/101" {
			_, _ = w.Write([]byte(runJSON))
			return
		}
		if r.URL.Path == "/repos/owner/repo/actions/jobs/201" {
			_, _ = w.Write([]byte(jobJSON))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ts.Close()

	client := NewClient("test-token", ts.URL, nil)
	run, err := client.GetWorkflowRun(context.Background(), "owner/repo", 101)
	if err != nil {
		t.Fatalf("unexpected error fetching workflow run: %v", err)
	}
	if run.ID != 101 || run.Status != "completed" || run.Conclusion != "success" {
		t.Errorf("unexpected workflow run: %+v", run)
	}

	job, err := client.GetWorkflowJob(context.Background(), "owner/repo", 201)
	if err != nil {
		t.Fatalf("unexpected error fetching workflow job: %v", err)
	}
	if job.ID != 201 || job.Status != "completed" || job.Conclusion != "success" {
		t.Errorf("unexpected workflow job: %+v", job)
	}
}

func TestGetWorkflowFile(t *testing.T) {
	body, code := `{"encoding":"base64","content":"am9iczoK\nICB0OiB7fQo="}`, http.StatusOK
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/contents/.github/workflows/ci.yml" || r.URL.Query().Get("ref") != "abc" {
			t.Errorf("unexpected request %s", r.URL)
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	defer ts.Close()
	c := NewClient("t", ts.URL, ts.Client())

	text, err := c.GetWorkflowFile(context.Background(), "o/r", ".github/workflows/ci.yml", "abc")
	if err != nil || text != "jobs:\n  t: {}\n" {
		t.Fatalf("got %q, %v", text, err)
	}
	for name, tc := range map[string]struct {
		body string
		code int
	}{
		"http error":     {`{}`, http.StatusNotFound},
		"wrong encoding": {`{"encoding":"none","content":"x"}`, http.StatusOK},
		"bad base64":     {`{"encoding":"base64","content":"%%%"}`, http.StatusOK},
	} {
		body, code = tc.body, tc.code
		if _, err := c.GetWorkflowFile(context.Background(), "o/r", ".github/workflows/ci.yml", "abc"); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

// A run's jobs span several pages; when one cannot be read, the jobs that were
// listed say so.
func TestListActiveJobs_ReadsEveryPageOfARun(t *testing.T) {
	for name, c := range map[string]struct {
		page2      string // "" fails
		jobs       int
		incomplete bool
	}{
		"both pages":    {`{"total_count":120,"jobs":[%s]}`, 120, false},
		"failed page":   {"", 100, true},
		"shorter now":   {`{"total_count":120,"jobs":[]}`, 100, true},
		"total unknown": {`{"jobs":[%s]}`, 120, false},
	} {
		page := func(from, to int) string {
			var jobs []string
			for i := from; i < to; i++ {
				jobs = append(jobs, fmt.Sprintf(`{"id":%d,"name":"j%d","status":"in_progress"}`, i+1, i+1))
			}
			return strings.Join(jobs, ",")
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch q := r.URL.Query(); {
			case q.Get("status") == "queued":
				_, _ = fmt.Fprint(w, `{"workflow_runs":[]}`)
			case q.Get("status") == "in_progress":
				_, _ = fmt.Fprint(w, `{"workflow_runs":[{"id":7}]}`)
			case q.Get("page") == "2" && c.page2 == "":
				w.WriteHeader(http.StatusBadGateway)
			case q.Get("page") == "2" && !strings.Contains(c.page2, "%s"):
				_, _ = fmt.Fprint(w, c.page2)
			case q.Get("page") == "2":
				_, _ = fmt.Fprintf(w, c.page2, page(100, 120))
			default:
				_, _ = fmt.Fprintf(w, `{"total_count":120,"jobs":[%s]}`, page(0, 100))
			}
		}))
		jobs, err := NewClient("", srv.URL, srv.Client()).ListActiveJobs(context.Background(), "o/r")
		srv.Close()
		if errors.Is(err, ErrJobsIncomplete) != c.incomplete || len(jobs) != c.jobs {
			t.Errorf("%s: %d jobs, %v; want %d", name, len(jobs), err, c.jobs)
			continue
		}
		if last := jobs[len(jobs)-1]; *last.StagesTotal != c.jobs || last.RunIncomplete != c.incomplete || jobs[0].RunIncomplete != c.incomplete {
			t.Errorf("%s: stages %d, incomplete %v", name, *last.StagesTotal, last.RunIncomplete)
		}
	}
}
