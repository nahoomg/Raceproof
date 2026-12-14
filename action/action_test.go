// Package action tests the GitHub Action's scripts. The scripts are bash;
// these tests run them with a fake gh and a fake raceproof on PATH.
package action

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nahoomg/raceproof/internal/app"
)

// fakeGH records each call's arguments in $FAKE_GH_LOG. A comment-list call
// runs its --jq filter on $FAKE_GH_COMMENTS with jq; a call fails with a 403
// when $FAKE_GH_FAIL matches its method (GET, POST or PATCH).
const fakeGH = `#!/usr/bin/env bash
echo "$*" >>"$FAKE_GH_LOG"
method=GET
filter=""
while (($#)); do
  case "$1" in
    -X) method="$2"; shift ;;
    --jq) filter="$2"; shift ;;
  esac
  shift
done
if [[ "${FAKE_GH_FAIL:-}" == "$method" ]]; then
  echo "gh: Resource not accessible by integration (HTTP 403)" >&2
  exit 1
fi
if [[ -n "$filter" ]]; then
  jq -r "$filter" "$FAKE_GH_COMMENTS"
fi
`

type harness struct {
	t    *testing.T
	dir  string
	env  map[string]string
	repo string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o750); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(bin, "gh"), fakeGH, 0o700)
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, dir: dir, repo: root, env: map[string]string{
		"PATH":                bin + ":" + os.Getenv("PATH"),
		"HOME":                dir,
		"RUNNER_TEMP":         dir,
		"GITHUB_OUTPUT":       filepath.Join(dir, "output"),
		"GITHUB_STEP_SUMMARY": filepath.Join(dir, "summary"),
		"GITHUB_ACTION_PATH":  root,
		"GITHUB_REPOSITORY":   "octo/shop",
		"FAKE_GH_LOG":         filepath.Join(dir, "gh.log"),
		"FAKE_GH_COMMENTS":    filepath.Join(dir, "comments.json"),
	}}
	write(t, h.env["FAKE_GH_COMMENTS"], "[]", 0o600)
	return h
}

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Clean(path))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

// run runs one of the scripts and returns its exit code and output.
func (h *harness) run(script string, args ...string) (int, string) {
	h.t.Helper()
	out := filepath.Join(h.dir, "script.out")
	codeFile := filepath.Join(h.dir, "script.code")
	cmd := `"$0" "$@" >"` + out + `" 2>&1; echo $? >"` + codeFile + `"`
	var env []string
	for k, v := range h.env {
		env = append(env, k+"="+v)
	}
	argv := append([]string{"bash", "-c", cmd, filepath.Join(h.repo, "action", script)}, args...)
	if err := app.RunCommand(context.Background(), argv, h.dir, env, time.Minute); err != nil {
		h.t.Fatal(err)
	}
	code, err := strconv.Atoi(strings.TrimSpace(read(h.t, codeFile)))
	if err != nil {
		h.t.Fatal(err)
	}
	return code, read(h.t, out)
}

func (h *harness) prComment() {
	h.env["RP_EVENT"] = "pull_request"
	h.env["RP_PR"] = "12"
	write(h.t, filepath.Join(h.dir, "raceproof.md"), "<!-- raceproof-report -->\n## raceproof: 1 endpoint with a race, out of 1\n", 0o600)
}

func TestAC10_2_UpdatesExistingComment(t *testing.T) {
	h := newHarness(t)
	h.prComment()
	write(t, h.env["FAKE_GH_COMMENTS"], `[
		{"id": 5, "user": {"type": "User"}, "body": "<!-- raceproof-report -->\nquoted by a person"},
		{"id": 77, "user": {"type": "Bot"}, "body": "<!-- raceproof-report -->\nold report"},
		{"id": 78, "user": {"type": "Bot"}, "body": "another bot"}
	]`, 0o600)
	code, out := h.run("comment.sh")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	log := read(t, h.env["FAKE_GH_LOG"])
	if !strings.Contains(log, "-X PATCH repos/octo/shop/issues/comments/77 -F body=@") || strings.Contains(log, "POST") {
		t.Errorf("gh calls:\n%s", log)
	}
}

func TestAC10_2_CreatesCommentWhenNone(t *testing.T) {
	h := newHarness(t)
	h.prComment()
	code, out := h.run("comment.sh")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	log := read(t, h.env["FAKE_GH_LOG"])
	if !strings.Contains(log, "-X POST repos/octo/shop/issues/12/comments -F body=@") || strings.Contains(log, "PATCH") {
		t.Errorf("gh calls:\n%s", log)
	}
}

func TestAC10_2_ReadOnlyTokenWarns(t *testing.T) {
	for _, method := range []string{"GET", "POST"} {
		h := newHarness(t)
		h.prComment()
		h.env["FAKE_GH_FAIL"] = method
		code, out := h.run("comment.sh")
		if code != 0 || !strings.Contains(out, "::warning::raceproof couldn't comment: the token is read-only") {
			t.Errorf("%s fails: exit %d, output %q", method, code, out)
		}
	}
}

func TestAC10_2_NoCommentOutsidePullRequests(t *testing.T) {
	h := newHarness(t)
	h.prComment()
	h.env["RP_EVENT"] = "push"
	if code, out := h.run("comment.sh"); code != 0 || read(t, h.env["FAKE_GH_LOG"]) != "" {
		t.Errorf("exit %d, output %q, gh was called", code, out)
	}
}

func TestAC10_3_PullRequestTargetRefused(t *testing.T) {
	h := newHarness(t)
	h.env["RP_EVENT"] = "pull_request_target"
	code, out := h.run("run.sh", "guard")
	if code != 2 || !strings.Contains(out, "::error::raceproof refuses pull_request_target") {
		t.Errorf("exit %d, output %q", code, out)
	}
	h.env["RP_EVENT"] = "pull_request"
	if code, out := h.run("run.sh", "guard"); code != 0 {
		t.Errorf("pull_request: exit %d, output %q", code, out)
	}
}

// fakeRaceproof writes the reports a check with a race would write, and
// exits 1. It records its arguments in $RUNNER_TEMP/args.
const fakeRaceproof = `#!/usr/bin/env bash
echo "$*" >"$RUNNER_TEMP/args"
for a in "$@"; do
  case "$a" in
    json=*) printf '{\n  "schema": 1,\n  "verdict": "race",\n  "endpoints": [\n    {\n      "verdict": "no-race-found"\n    }\n  ]\n}\n' >"${a#json=}" ;;
    markdown=*) printf '<!-- raceproof-report -->\n## report\n' >"${a#markdown=}" ;;
  esac
done
exit 1
`

// TestAC10_1_RunSetsVerdictAndSummary covers run.sh locally; the
// action-test workflow runs the whole action on GitHub.
func TestAC10_1_RunSetsVerdictAndSummary(t *testing.T) {
	h := newHarness(t)
	bin := filepath.Join(h.dir, "fake-raceproof")
	write(t, bin, fakeRaceproof, 0o700)
	h.env["RP_BINARY"] = bin
	h.env["RP_CONFIG"] = "rp.toml"
	h.env["RP_FAIL_ON"] = "inconclusive"
	h.env["RP_ARGS"] = "--confirm 3 --endpoint redeem"
	code, out := h.run("run.sh", "run")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if got := read(t, h.env["GITHUB_OUTPUT"]); got != "verdict=race\nexit-code=1\n" {
		t.Errorf("outputs %q", got)
	}
	if got := read(t, h.env["GITHUB_STEP_SUMMARY"]); !strings.HasPrefix(got, "<!-- raceproof-report -->") {
		t.Errorf("summary %q", got)
	}
	args := read(t, filepath.Join(h.dir, "args"))
	want := "check --config rp.toml --fail-on inconclusive --write json=" + h.dir + "/raceproof.json --write markdown=" + h.dir + "/raceproof.md --confirm 3 --endpoint redeem"
	if strings.TrimSpace(args) != want {
		t.Errorf("args\n got %q\nwant %q", args, want)
	}
	// No report: the verdict is error.
	write(t, bin, "#!/usr/bin/env bash\nexit 3\n", 0o700)
	write(t, h.env["GITHUB_OUTPUT"], "", 0o600)
	if code, out := h.run("run.sh", "run"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if got := read(t, h.env["GITHUB_OUTPUT"]); got != "verdict=error\nexit-code=3\n" {
		t.Errorf("outputs %q", got)
	}
}
