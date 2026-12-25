package github

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/el-j/run-zero/pkg/state"
)

type workflowRunsResponse struct {
	TotalCount   int           `json:"total_count"`
	WorkflowRuns []WorkflowRun `json:"workflow_runs"`
}

// WorkflowRun represents a GitHub Actions workflow run.
type WorkflowRun struct {
	// ID Unique workflow run or job identifier.
	ID int64 `json:"id"`
	// Name Workflow or job name.
	Name string `json:"name"`
	// HeadBranch Branch associated with the workflow run.
	HeadBranch string `json:"head_branch"`
	// Status Current workflow run or job status.
	Status string `json:"status"`
	// Conclusion Final workflow run or job result.
	Conclusion string `json:"conclusion"`
	// HTMLURL Browser URL for the workflow object.
	HTMLURL string `json:"html_url"`
	// RunAttempt Attempt number for this workflow run.
	RunAttempt int `json:"run_attempt"`
	// CreatedAt RFC3339 timestamp when the run or job was created.
	CreatedAt string `json:"created_at"`
	// UpdatedAt RFC3339 timestamp when the workflow run was last updated.
	UpdatedAt string `json:"updated_at"`
	// WorkflowName Display name of the workflow.
	WorkflowName *string `json:"workflow_name,omitempty"`
	// Path Repository path of the workflow file, e.g. .github/workflows/ci.yml.
	Path string `json:"path"`
	// HeadSHA Commit the run executes.
	HeadSHA string `json:"head_sha"`
}

type workflowRun = WorkflowRun

type workflowJobsResponse struct {
	TotalCount int           `json:"total_count"`
	Jobs       []WorkflowJob `json:"jobs"`
}

type workflowStep struct {
	Name       string  `json:"name"`
	Status     string  `json:"status"`
	Conclusion *string `json:"conclusion,omitempty"`
	Number     int     `json:"number"`
}

// WorkflowJob represents a single job within a GitHub Actions workflow run.
type WorkflowJob struct {
	// ID Unique workflow run or job identifier.
	ID int64 `json:"id"`
	// RunID Identifier of the workflow run containing the job.
	RunID int64 `json:"run_id"`
	// Name Workflow or job name.
	Name string `json:"name"`
	// Status Current workflow run or job status.
	Status string `json:"status"`
	// Conclusion Final workflow run or job result.
	Conclusion string `json:"conclusion"`
	// CreatedAt RFC3339 timestamp when the run or job was created.
	CreatedAt string `json:"created_at"`
	// StartedAt RFC3339 timestamp when the job started.
	StartedAt *string `json:"started_at,omitempty"`
	// CompletedAt RFC3339 timestamp when the job completed.
	CompletedAt *string `json:"completed_at,omitempty"`
	// HTMLURL Browser URL for the workflow object.
	HTMLURL string `json:"html_url"`
	// Labels Runner labels required by the job.
	Labels []string `json:"labels"`
	// RunnerName Name of the runner executing the job.
	RunnerName *string `json:"runner_name,omitempty"`
	// Steps Workflow steps included in the job.
	Steps []workflowStep `json:"steps,omitempty"`
}

type workflowJob = WorkflowJob

// GetWorkflowRun retrieves a single workflow run by ID.
func (c *Client) GetWorkflowRun(ctx context.Context, repo string, runID int64) (*WorkflowRun, error) {
	endpoint := fmt.Sprintf("/repos/%s/actions/runs/%d", repo, runID)
	var run WorkflowRun
	if _, err := c.DoRequest(ctx, "GET", endpoint, nil, &run); err != nil {
		return nil, err
	}
	return &run, nil
}

// GetWorkflowJob retrieves a single workflow job by ID.
func (c *Client) GetWorkflowJob(ctx context.Context, repo string, jobID int64) (*WorkflowJob, error) {
	endpoint := fmt.Sprintf("/repos/%s/actions/jobs/%d", repo, jobID)
	var job WorkflowJob
	if _, err := c.DoRequest(ctx, "GET", endpoint, nil, &job); err != nil {
		return nil, err
	}
	return &job, nil
}

// ErrJobsIncomplete is returned along with the jobs that could be listed when
// others could not: a job missing from such a list may well be running.
var ErrJobsIncomplete = errors.New("some jobs could not be listed")

// ListActiveJobs finds queued and in-progress workflow jobs in repo, calculating
// stage & step progress. The jobs are usable, but not all, if the error is
// ErrJobsIncomplete.
func (c *Client) ListActiveJobs(ctx context.Context, repo string) ([]state.QueuedJob, error) {
	allRuns, allComplete, err := c.listActiveRuns(ctx, repo)
	if err != nil {
		return nil, err
	}

	var activeJobs []state.QueuedJob
	for _, run := range allRuns {
		jobs, complete := c.listRunJobs(ctx, repo, run.ID)
		allComplete = allComplete && complete
		stagesTotal := len(jobs)
		stagesDone := 0
		for _, j := range jobs {
			if j.Status == "completed" {
				stagesDone++
			}
		}

		for _, j := range jobs {
			if j.Status == "queued" || j.Status == "in_progress" {
				active := activeJob(repo, run, j, stagesDone, stagesTotal)
				active.RunIncomplete = !complete
				activeJobs = append(activeJobs, active)
			}
		}
	}

	if !allComplete {
		return activeJobs, ErrJobsIncomplete
	}
	return activeJobs, nil
}

// listRunJobs returns the jobs of a run, reading page after page. complete is
// false when some could not be read.
func (c *Client) listRunJobs(ctx context.Context, repo string, runID int64) (jobs []workflowJob, complete bool) {
	total := 0
	for page := 1; ; page++ {
		endpoint := fmt.Sprintf("/repos/%s/actions/runs/%d/jobs?per_page=100&page=%d", repo, runID, page)
		var resp workflowJobsResponse
		if _, err := c.DoRequest(ctx, "GET", endpoint, nil, &resp); err != nil {
			return jobs, false
		}
		jobs = append(jobs, resp.Jobs...)
		total = max(total, resp.TotalCount)
		if len(jobs) >= total || len(resp.Jobs) == 0 {
			return jobs, len(jobs) >= total
		}
	}
}

// listActiveRuns returns the repo's queued runs, plus its in-progress ones,
// without duplicates. complete is false when there are more than one page holds.
func (c *Client) listActiveRuns(ctx context.Context, repo string) (runs []workflowRun, complete bool, err error) {
	seen := make(map[int64]bool)
	complete = true
	for _, status := range []string{"queued", "in_progress"} {
		var resp workflowRunsResponse
		endpoint := fmt.Sprintf("/repos/%s/actions/runs?status=%s&per_page=100", repo, status)
		if _, err := c.DoRequest(ctx, "GET", endpoint, nil, &resp); err != nil {
			return nil, false, err // half a list would make the running jobs look finished
		}
		complete = complete && len(resp.WorkflowRuns) >= resp.TotalCount
		for _, r := range resp.WorkflowRuns {
			if !seen[r.ID] {
				seen[r.ID] = true
				runs = append(runs, r)
			}
		}
	}
	return runs, complete, nil
}

// activeJob builds the dashboard view of one queued or in-progress job.
func activeJob(repo string, run workflowRun, j workflowJob, stagesDone, stagesTotal int) state.QueuedJob {
	cAt := j.CreatedAt
	hb := run.HeadBranch
	att := run.RunAttempt
	wName := run.Name
	if run.WorkflowName != nil {
		wName = *run.WorkflowName
	}
	runURL := fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, run.ID)
	jobURL := j.HTMLURL
	if jobURL == "" {
		jobURL = fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", repo, run.ID, j.ID)
	}
	var steps []state.StepInfo
	for _, st := range j.Steps {
		steps = append(steps, state.StepInfo{Number: st.Number, Name: st.Name, Status: st.Status})
	}

	stepsTotal := len(j.Steps)
	stepsCompleted, currentStep := stepProgress(j)
	var progressPct *int
	if stepsTotal > 0 {
		pct := (stepsCompleted * 100) / stepsTotal
		progressPct = &pct
	} else {
		// j belongs to its run, so stagesTotal is at least 1.
		pct := (stagesDone * 100) / stagesTotal
		progressPct = &pct
	}

	return state.QueuedJob{
		WorkflowPath:   run.Path,
		HeadSHA:        run.HeadSHA,
		Steps:          steps,
		ID:             j.ID,
		RunID:          run.ID,
		Name:           j.Name,
		WorkflowName:   &wName,
		HeadBranch:     &hb,
		RunAttempt:     &att,
		Status:         j.Status,
		CreatedAt:      &cAt,
		StartedAt:      j.StartedAt,
		Labels:         j.Labels,
		HTMLURL:        jobURL,
		Repo:           repo,
		RunURL:         &runURL,
		RunnerName:     j.RunnerName,
		StagesDone:     &stagesDone,
		StagesTotal:    &stagesTotal,
		StepsCompleted: &stepsCompleted,
		StepsTotal:     &stepsTotal,
		CurrentStep:    currentStep,
		ProgressPct:    progressPct,
	}
}

// stepProgress counts a job's completed steps and names the step it is on: the
// first in-progress step, else the first unfinished one, else a generic label
// while the job runs.
func stepProgress(j workflowJob) (int, *string) {
	completed := 0
	var current *string
	for _, st := range j.Steps {
		if st.Status == "completed" {
			completed++
		} else if st.Status == "in_progress" && current == nil {
			sName := st.Name
			current = &sName
		}
	}
	if current == nil && completed < len(j.Steps) {
		sName := j.Steps[completed].Name
		current = &sName
	}
	if current == nil && j.Status == "in_progress" {
		defaultStage := "Executing workflow job..."
		current = &defaultStage
	}
	return completed, current
}

// ListQueuedJobs finds pending workflow jobs waiting for runner allocation in
// repo. Jobs that could not be listed are left out.
func (c *Client) ListQueuedJobs(ctx context.Context, repo string) ([]state.QueuedJob, error) {
	all, err := c.ListActiveJobs(ctx, repo)
	if err != nil && !errors.Is(err, ErrJobsIncomplete) {
		return nil, err
	}
	var queued []state.QueuedJob
	for _, j := range all {
		if j.Status == "queued" {
			queued = append(queued, j)
		}
	}
	return queued, nil
}

// GetWorkflowFile returns the text of the workflow file at path in repo, as of
// commit ref.
func (c *Client) GetWorkflowFile(ctx context.Context, repo, path, ref string) (string, error) {
	endpoint := fmt.Sprintf("/repos/%s/contents/%s?ref=%s", repo, path, url.QueryEscape(ref))
	var body struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if _, err := c.DoRequest(ctx, "GET", endpoint, nil, &body); err != nil {
		return "", err
	}
	if body.Encoding != "base64" {
		return "", fmt.Errorf("unexpected workflow file encoding %q", body.Encoding)
	}
	data, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(body.Content, "\n", ""))
	if err != nil {
		return "", fmt.Errorf("failed decoding workflow file: %w", err)
	}
	return string(data), nil
}
