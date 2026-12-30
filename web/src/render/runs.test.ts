import { beforeEach, describe, expect, it } from "vitest";
import { completed, queued } from "../../test/factories";
import { pinClockAndLocale } from "../../test/helpers";
import { type CompletedJob, type QueuedJob } from "../api/client";
import {
  groupJobsByRun,
  isGitHubHostedJob,
  renderGroupedCompletedCards,
  renderGroupedCompletedTable,
  renderGroupedQueueCards,
  renderGroupedQueueTable,
} from "./runs";

describe("isGitHubHostedJob", () => {
  it("detects GitHub-hosted runners by runner_name", () => {
    expect(isGitHubHostedJob({ runner_name: "GitHub Actions 2" })).toBe(true);
    expect(isGitHubHostedJob({ runner_name: "hosted-agent-1" })).toBe(true);
    expect(isGitHubHostedJob({ runner_name: "runzero-j123-amd64" })).toBe(false);
  });

  it("detects GitHub-hosted runners by labels", () => {
    expect(isGitHubHostedJob({ labels: ["ubuntu-latest"] })).toBe(true);
    expect(isGitHubHostedJob({ labels: ["macos-14"] })).toBe(true);
    expect(isGitHubHostedJob({ labels: ["windows-latest"] })).toBe(true);
    expect(isGitHubHostedJob({ labels: ["github-hosted"] })).toBe(true);
    expect(isGitHubHostedJob({ labels: ["self-hosted", "arm64", "linux"] })).toBe(false);
    expect(isGitHubHostedJob({ labels: ["linux", "arm64"] })).toBe(false);
    expect(isGitHubHostedJob({})).toBe(false);
  });

  it("does not mistake a hosted-label job run-zero took for a GitHub-hosted one", () => {
    const labels = ["ubuntu-latest"];
    expect(isGitHubHostedJob({ labels, runner_name: "runzero-j1-r2-amd64-hosted-ab" })).toBe(false);
    expect(isGitHubHostedJob({ labels, route_reason: "minutes-low", queue_position: 1 })).toBe(false);
    expect(isGitHubHostedJob({ labels, route_reason: "minutes-ok" })).toBe(true);
    expect(isGitHubHostedJob({ labels, queue_position: 1 })).toBe(true);
    expect(isGitHubHostedJob({ labels, runner_name: "GitHub Actions 3", route_reason: "minutes-ok", queue_position: 1 })).toBe(true);
  });
});

describe("groupJobsByRun", () => {
  it("groups jobs by repo and run_id, filling group metadata", () => {
    const j1: QueuedJob = {
      id: 1,
      run_id: 100,
      name: "job-1",
      repo: "org/repo-a",
      status: "queued",
      labels: ["self-hosted"],
      html_url: "http://job1",
    };
    const j2: QueuedJob = {
      id: 2,
      run_id: 100,
      name: "job-2",
      repo: "org/repo-a",
      workflow_name: "CI Workflow",
      head_branch: "feature-x",
      run_url: "http://run100",
      status: "in_progress",
      labels: ["ubuntu-latest"],
      html_url: "http://job2",
    };
    const j3: QueuedJob = {
      id: 3,
      run_id: 200,
      name: "job-3",
      repo: "org/repo-b",
      status: "queued",
      labels: [],
      html_url: "http://job3",
    };
    const j4: QueuedJob = {
      id: 4,
      run_id: 0,
      name: "job-4",
      repo: "",
      status: "queued",
      labels: [],
      html_url: "http://job4",
    };

    const grouped = groupJobsByRun([j1, j2, j3, j4]);
    expect(grouped).toHaveLength(3);

    expect(grouped[0].runId).toBe(100);
    expect(grouped[0].workflowName).toBe("CI Workflow");
    expect(grouped[0].headBranch).toBe("feature-x");
    expect(grouped[0].runUrl).toBe("http://run100");
    expect(grouped[0].isGitHubHosted).toBe(true);
    expect(grouped[0].jobs).toHaveLength(2);

    expect(grouped[1].runId).toBe(200);
    expect(grouped[1].workflowName).toBe("Workflow");
    expect(grouped[1].runUrl).toBe("https://github.com/org/repo-b/actions/runs/200");
    expect(grouped[1].isGitHubHosted).toBe(false);

    expect(grouped[2].runId).toBe(0);
    expect(grouped[2].runUrl).toBe("");
  });
});

describe("renderGroupedQueueCards and renderGroupedQueueTable", () => {
  const queuedRuns = groupJobsByRun([
    {
      id: 10,
      run_id: 50,
      name: "build",
      workflow_name: "Build & Test",
      repo: "my-org/core",
      head_branch: "main",
      run_url: "http://run50",
      status: "in_progress",
      queue_position: 1,
      started_at: "2026-01-01T00:00:00Z",
      labels: ["arm64"],
      html_url: "http://job10",
    },
    {
      id: 11,
      run_id: 50,
      name: "test",
      repo: "my-org/core",
      status: "queued",
      queue_position: 2,
      waiting_reason: "slot limit",
      created_at: "2026-01-01T00:01:00Z",
      labels: ["linux"],
      html_url: "http://job11",
    },
    {
      id: 20,
      run_id: 60,
      name: "lint",
      workflow_name: "Linting",
      repo: "my-org/docs",
      status: "queued",
      labels: ["ubuntu-latest"],
      html_url: "http://job20",
    },
    {
      id: 30,
      run_id: undefined as unknown as number,
      name: "orphan",
      repo: "",
      status: "queued",
      labels: undefined as unknown as string[],
      html_url: "http://orphan",
    },
  ]);

  it("renders queue cards with status, rank, labels and buttons", () => {
    const html = renderGroupedQueueCards(queuedRuns);
    expect(html).toContain("Build &amp; Test");
    expect(html).toContain("Rank #1");
    expect(html).toContain("RUNNING");
    expect(html).toContain("ARM64");
    expect(html).toContain("slot limit");
    expect(html).toContain("☁️ GITHUB-HOSTED");
    expect(html).toContain("⚡ Run Now");
    expect(html).toContain("✕ Cancel Run");
  });

  it("renders queue table rows with stacked entries", () => {
    const html = renderGroupedQueueTable(queuedRuns);
    expect(html).toContain("stacked-run-row");
    expect(html).toContain("#1");
    expect(html).toContain("Build &amp; Test");
    expect(html).toContain("RUNNING");
    expect(html).toContain("☁️ GITHUB");
    expect(html).toContain("Run #50 ↗");
    expect(html).toContain("2 jobs");
    expect(html).toContain("Cancel Run");
  });
});

describe("renderGroupedCompletedCards and renderGroupedCompletedTable", () => {
  const completedRuns = groupJobsByRun([
    {
      id: 101,
      run_id: 70,
      name: "build",
      workflow_name: "Release Pipeline",
      repo: "my-org/app",
      head_branch: "release-v1",
      run_url: "http://run70",
      conclusion: "success",
      duration_sec: 120,
      completed_at: "2026-01-02T12:00:00Z",
      labels: ["self-hosted"],
      html_url: "http://job101",
    },
    {
      id: 102,
      run_id: 70,
      name: "test",
      repo: "my-org/app",
      conclusion: "success",
      duration_sec: 45,
      completed_at: "2026-01-02T12:01:00Z",
      labels: ["self-hosted"],
      html_url: "http://job102",
    },
    {
      id: 201,
      run_id: 80,
      name: "deploy",
      workflow_name: "Production Deploy",
      repo: "my-org/app",
      conclusion: "failure",
      failure_reason: "Timed out connecting to registry",
      duration_sec: 60,
      completed_at: "2026-01-02T13:00:00Z",
      labels: ["ubuntu-latest"],
      html_url: "http://job201",
    },
    {
      id: 301,
      run_id: 90,
      name: "custom",
      workflow_name: "Custom Run",
      repo: "my-org/app",
      conclusion: "cancelled",
      failed_step: "step-lint",
      labels: [],
      html_url: "",
    },
    {
      id: 401,
      run_id: 110,
      name: "empty",
      repo: "my-org/app",
      conclusion: "",
      labels: [],
      html_url: "",
    },
  ]);

  it("renders completed cards with success, failure reasons, and retry buttons", () => {
    const html = renderGroupedCompletedCards(completedRuns);
    expect(html).toContain("Release Pipeline");
    expect(html).toContain("SUCCESS");
    expect(html).toContain("Production Deploy");
    expect(html).toContain("FAILURE");
    expect(html).toContain("Timed out connecting to registry");
    expect(html).toContain("☁️ GITHUB-HOSTED");
    expect(html).toContain("COMPLETED");
    expect(html).toContain("Retry failed jobs");
  });

  it("renders completed table rows with stacked entries and links", () => {
    const html = renderGroupedCompletedTable(completedRuns);
    expect(html).toContain("stacked-completed-row");
    expect(html).toContain("SUCCESS");
    expect(html).toContain("FAILED");
    expect(html).toContain("Release Pipeline #70");
    expect(html).toContain("2 jobs in run");
    expect(html).toContain("Retry failed");
  });
});

describe("route reason in the grouped queue views", () => {
  const job = (id: number, route_reason?: string): QueuedJob => ({
    id,
    run_id: 100,
    name: `job-${id}`,
    repo: "org/repo",
    status: "queued",
    labels: [],
    html_url: "http://j",
    route_reason,
  });
  const html = (jobs: QueuedJob[]) => [
    renderGroupedQueueCards(groupJobsByRun(jobs)),
    renderGroupedQueueTable(groupJobsByRun(jobs)),
  ];

  it("shows the badge only for jobs that carry a reason", () => {
    for (const h of html([job(1, "mode zero"), job(2)])) {
      expect(h.match(/route-reason-badge/g)).toHaveLength(1);
      expect(h).toContain("mode zero");
    }
  });

  it("shows no badge when no job has a reason", () => {
    for (const h of html([job(1)])) expect(h).not.toContain("route-reason-badge");
  });

  it("escapes an HTML reason", () => {
    for (const h of html([job(1, "<img onerror=x>")])) {
      expect(h).not.toContain("<img onerror=x>");
      expect(h).toContain("&lt;img onerror=x&gt;");
    }
  });
});

describe("route reason in the grouped completed views", () => {
  const done = (id: number, conclusion: string, route_reason?: string): CompletedJob => ({
    id,
    run_id: 500,
    name: `job-${id}`,
    repo: "org/repo",
    conclusion,
    labels: [],
    html_url: "http://j",
    route_reason,
  });
  const html = (jobs: CompletedJob[]) => [
    renderGroupedCompletedCards(groupJobsByRun(jobs)),
    renderGroupedCompletedTable(groupJobsByRun(jobs)),
  ];

  it("shows the badge only for jobs that carry a reason (done and failed)", () => {
    for (const h of html([done(1, "success", "minutes-low"), done(2, "failure", "mode zero"), done(3, "success")])) {
      expect(h.match(/route-reason-badge/g)).toHaveLength(2);
      expect(h).toContain("minutes-low");
      expect(h).toContain("mode zero");
    }
  });

  it("shows no badge when no job has a reason", () => {
    for (const h of html([done(1, "failure")])) expect(h).not.toContain("route-reason-badge");
  });

  it("escapes an HTML reason", () => {
    for (const h of html([done(1, "failure", "<img onerror=x>")])) {
      expect(h).not.toContain("<img onerror=x>");
      expect(h).toContain("&lt;img onerror=x&gt;");
    }
  });
});

describe("stale jobs", () => {
  it("are flagged with the reason in cards and table rows", () => {
    const runs = groupJobsByRun([
      { id: 1, run_id: 5, name: "build", status: "in_progress", labels: [], html_url: "u", repo: "o/r", stale_reason: "runner is gone" },
    ]);
    expect(renderGroupedQueueCards(runs)).toContain("runner is gone");
    expect(renderGroupedQueueTable(runs)).toContain("runner is gone");
  });
});

describe("hosted label and runner name shapes", () => {
  it("wants the whole label shape, in any case", () => {
    for (const l of ["Ubuntu-24.04", "macos-15", "WINDOWS-2022", "GitHub-Hosted", "ubuntu-latest-arm"]) {
      expect(isGitHubHostedJob({ labels: [l] }), l).toBe(true);
    }
    for (const l of ["my-ubuntu-latest", "ubuntu-gpu", "ubuntu", "not-github-hosted"]) {
      expect(isGitHubHostedJob({ labels: [l] }), l).toBe(false);
    }
    expect(isGitHubHostedJob({ labels: ["self-hosted", "macos-14"] })).toBe(true);
  });

  it("lets a runzero-* name win, wherever GitHub's own names would match", () => {
    expect(isGitHubHostedJob({ runner_name: "runzero-j1-hosted" })).toBe(false);
    expect(isGitHubHostedJob({ runner_name: "x-runzero-hosted" })).toBe(true);
    expect(isGitHubHostedJob({ runner_name: "my-own-box" })).toBe(false);
  });
});

describe("groupJobsByRun metadata", () => {
  it("keeps the first job's workflow and branch, and takes the last run URL", () => {
    const [g, ...rest] = groupJobsByRun([
      queued({ workflow_name: "CI", head_branch: "main", run_url: "http://first" }),
      queued({ id: 2, workflow_name: "Other", head_branch: "dev", run_url: "http://second" }),
      queued({ id: 3 }),
    ]);
    expect(rest).toEqual([]);
    expect(g).toMatchObject({ workflowName: "CI", headBranch: "main", runUrl: "http://second", isGitHubHosted: false });
    expect(g.jobs.map((j) => j.id)).toEqual([1, 2, 3]);
  });

  it("keeps the placeholder name until a job names the workflow", () => {
    const unnamed = groupJobsByRun([queued(), queued({ id: 2 })]);
    expect(unnamed[0].workflowName).toBe("Workflow");
    expect(unnamed[0].headBranch).toBeUndefined();
    expect(groupJobsByRun([queued(), queued({ workflow_name: "CI" })])[0].workflowName).toBe("CI");
  });

  it("stays GitHub-hosted when a later job is not", () => {
    const [g] = groupJobsByRun([queued({ labels: ["ubuntu-latest"] }), queued({ id: 2 })]);
    expect(g.isGitHubHosted).toBe(true);
  });

  it("separates equal run ids of different repos, and links only complete runs", () => {
    const groups = groupJobsByRun([
      queued({ repo: "o/a", run_id: 7 }),
      queued({ repo: "o/b", run_id: 7 }),
      queued({ repo: "o/a", run_id: 0 }),
      queued({ repo: "", run_id: 7 }),
    ]);
    expect(groups.map((g) => g.runUrl)).toEqual([
      "https://github.com/o/a/actions/runs/7",
      "https://github.com/o/b/actions/runs/7",
      "",
      "",
    ]);
  });
});

/** Parses rendered markup; table rows need a table around them. */
const parse = (html: string) => {
  const box = document.createElement("div");
  box.innerHTML = html.trimStart().startsWith("<tr") ? `<table><tbody>${html}</tbody></table>` : html;
  return box;
};
const actions = (box: Element) =>
  [...box.querySelectorAll<HTMLElement>("[data-action]")].map((b) => `${b.dataset.action} ${b.dataset.repo} ${b.dataset.runId}`);

describe("rendered queue runs", () => {
  beforeEach(() => pinClockAndLocale("2026-01-05T12:00:00Z"));

  const runs = () =>
    groupJobsByRun([
      // Running next to waiting, ranked by the best position of the run.
      queued({ id: 1, run_id: 50, name: "wait", workflow_name: "Build & Test", head_branch: "main", queue_position: 3, waiting_reason: "slot limit", created_at: "2026-01-05T11:58:00Z" }),
      queued({ id: 2, run_id: 50, name: "run", status: "in_progress", queue_position: 2, started_at: "2026-01-05T11:59:00Z", created_at: "2026-01-05T11:00:00Z" }),
      // Left to GitHub: hosted, no rank, one job without labels to show.
      queued({ id: 3, run_id: 60, name: "lint", labels: ["ubuntu-latest"], route_reason: "minutes-ok" }),
      queued({ id: 4, run_id: 0, name: "orphan", repo: "", labels: undefined, stale_reason: "runner is gone" }),
    ]);

  it("match the snapshots as cards and table rows", () => {
    expect(renderGroupedQueueCards(runs())).toMatchSnapshot("cards");
    expect(renderGroupedQueueTable(runs())).toMatchSnapshot("table");
  });

  it("offer the run's actions with its repo and id", () => {
    const run = ["prioritize o/r 50", "cancel o/r 50", "rerun o/r 50", "rerun-failed o/r 50"];
    const jobs = ["prioritize o/r 50", "prioritize o/r 50"];
    for (const html of [renderGroupedQueueCards(runs().slice(0, 1)), renderGroupedQueueTable(runs().slice(0, 1))]) {
      expect(actions(parse(html))).toEqual([...jobs, ...run]);
    }
  });

  it("show the best rank, or none", () => {
    const ranks = (html: string) => [...parse(html).querySelectorAll("tr > td:first-child")].map((td) => td.textContent!.trim());
    expect(ranks(renderGroupedQueueTable(runs()))).toEqual(["#2", "—", "—"]);
    expect(renderGroupedQueueCards(runs()).match(/Rank #\d+/g)).toEqual(["Rank #2"]);
  });

  it("render nothing for no runs, and a run without jobs without failing", () => {
    expect(renderGroupedQueueCards([]) + renderGroupedQueueTable([])).toBe("");
    const empty = { ...runs()[0], jobs: [] };
    expect(parse(renderGroupedQueueTable([empty])).querySelectorAll("tr")).toHaveLength(1);
  });
});

describe("rendered completed runs", () => {
  beforeEach(() => pinClockAndLocale("2026-01-05T12:00:00Z"));

  const runs = () =>
    groupJobsByRun([
      completed({ id: 1, run_id: 70, name: "build", workflow_name: "Release", head_branch: "v1", conclusion: "Success", duration_sec: 0, completed_at: "2026-01-02T12:00:00Z", route_reason: "minutes-low" }),
      completed({ id: 2, run_id: 70, name: "test", conclusion: "SUCCESS", duration_sec: 45 }),
      completed({ id: 3, run_id: 80, name: "ok", workflow_name: "Mixed", labels: ["ubuntu-latest"] }),
      completed({ id: 4, run_id: 80, name: "deploy", conclusion: "Failure", failure_reason: "timed out", failed_step: "push" }),
      completed({ id: 5, run_id: 90, name: "lint", conclusion: "cancelled", failed_step: "step-lint", html_url: "" }),
      completed({ id: 6, run_id: 91, name: "empty", conclusion: "" }),
    ]);

  it("match the snapshots as cards and table rows", () => {
    expect(renderGroupedCompletedCards(runs())).toMatchSnapshot("cards");
    expect(renderGroupedCompletedTable(runs())).toMatchSnapshot("table");
  });

  it("sum up the run: success only when every job succeeded", () => {
    const status = (html: string, sel: string) => [...parse(html).querySelectorAll(sel)].map((e) => e.textContent);
    expect(status(renderGroupedCompletedCards(runs()), "article > div:first-child .badge")).toEqual(["SUCCESS", "FAILURE", "COMPLETED", "COMPLETED"]);
    expect(status(renderGroupedCompletedTable(runs()), "tr > td:first-child .jobs-status-pill")).toEqual(["SUCCESS", "FAILED", "FAILED", "FAILED"]);
  });

  it("offer a retry only for runs that did not succeed", () => {
    for (const html of [renderGroupedCompletedCards(runs()), renderGroupedCompletedTable(runs())]) {
      const retries = [...parse(html).querySelectorAll<HTMLElement>(".job-rerun-btn")];
      expect(retries.map((b) => `${b.dataset.repo} ${b.dataset.runId}`)).toEqual(["o/r 80", "o/r 90", "o/r 91"]);
    }
  });

  it("link a job without a page of its own to its run", () => {
    for (const html of [renderGroupedCompletedCards(runs()), renderGroupedCompletedTable(runs())]) {
      const link = [...parse(html).querySelectorAll("a")].find((a) => a.textContent!.includes("lint"))!;
      expect(link.getAttribute("href")).toBe("https://github.com/o/r/actions/runs/90");
    }
  });

  it("render nothing for no runs, and a run without jobs without failing", () => {
    expect(renderGroupedCompletedCards([]) + renderGroupedCompletedTable([])).toBe("");
    const empty = { ...runs()[0], jobs: [] };
    expect(renderGroupedCompletedCards([empty])).toContain('<div class="font-mono">—</div>');
    expect(renderGroupedCompletedTable([empty])).toContain("0 jobs in run");
  });

  it("treat a job without a conclusion as not succeeded", () => {
    const pending = groupJobsByRun([completed({ conclusion: undefined as unknown as string })]);
    expect(renderGroupedCompletedCards(pending)).toMatch(/>COMPLETED<[^]*>UNKNOWN</);
    expect(renderGroupedCompletedTable(pending)).toMatch(/>FAILED<[^]*>UNKNOWN</);
  });
});
