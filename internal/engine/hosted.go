package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"

	"gatehouse/internal/core"
)

// Merging through a pull request, with GitHub's own command line (gh), which the person has signed in.

type pull struct {
	URL, State, HeadRefOid, Mergeable string
	IsCrossRepository                 bool
	MergeCommit                       *struct{ Oid string }
	StatusCheckRollup                 []struct{ Name, Context, Status, Conclusion, State string }
}

const (
	pullFields   = "url,state,headRefOid,mergeable,isCrossRepository,mergeCommit,statusCheckRollup"
	noHostChecks = "none of the project's GitHub checks started"
)

func (e *Engine) gh(ctx context.Context, p core.Project, stdin string, args ...string) ([]byte, error) {
	bin, err := exec.LookPath("gh")
	if err != nil {
		return nil, errors.New("this project merges through pull requests, which needs the GitHub command line. Install gh, run gh auth login, then approve again")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	env := cleanEnv(func(n string) bool { return strings.HasPrefix(n, "GATEHOUSE_") || strings.HasPrefix(n, "GIT_") },
		"GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "NO_COLOR=1", e.mark("gh"))
	cmd := startable(ctx, p.Path, env, bin, args...)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr, cmd.Stdin = &out, &errs, strings.NewReader(stdin)
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, errors.New("GitHub did not answer in time")
		}
		return nil, errors.New(oneLine(hidePasswords(errs.String()), 500))
	}
	return out.Bytes(), nil
}

func (e *Engine) view(ctx context.Context, p core.Project, url string) (pr pull, err error) {
	out, err := e.gh(ctx, p, "", "pr", "view", url, "--json", pullFields)
	if err == nil {
		err = json.Unmarshal(out, &pr)
	}
	return pr, err
}

func (pr pull) merged(head string) bool { return pr.State == "MERGED" && pr.HeadRefOid == head }

// openPull sends the commit and finds or opens its pull request.
func (e *Engine) openPull(ctx context.Context, t *Task, p core.Project, b baseInfo) (string, error) {
	if _, err := e.git.run(ctx, p.Path, "push", "-q", "--no-verify", "origin", "+"+t.Head+":refs/heads/"+t.Branch); err != nil {
		return "", fmt.Errorf("the branch could not be sent to the remote: %w", err)
	}
	out, err := e.gh(ctx, p, "", "pr", "list", "--head="+t.Branch, "--base="+b.name, "--state=open", "--json", "url,isCrossRepository")
	if err != nil {
		return "", err
	}
	var open []pull
	json.Unmarshal(out, &open)
	for _, o := range open {
		if !o.IsCrossRepository && o.URL != "" {
			return o.URL, nil
		}
	}
	body := "Approved in Gatehouse by " + oneLine(t.Approver.Name, 100) + ".\n\nWhat was asked:\n\n" + t.Spec.Prompt + "\n"
	out, err = e.gh(ctx, p, body, "pr", "create", "--head="+t.Branch, "--base="+b.name, "--title="+oneLine(t.Spec.Title, 200), "--body-file=-")
	if err != nil {
		return "", fmt.Errorf("the pull request could not be opened: %w", err)
	}
	for _, w := range strings.Fields(string(out)) {
		if strings.HasPrefix(w, "https://") {
			return w, nil
		}
	}
	return "", errors.New("GitHub opened a pull request but did not say where. Approve again")
}

// hostChecks reads the pull request's own checks. Skipped and neutral ones count neither way.
func hostChecks(pr pull) (bad []string, running, good int) {
	for _, c := range pr.StatusCheckRollup {
		switch s := strings.ToUpper(c.Conclusion + c.State); {
		case c.Status != "" && !strings.EqualFold(c.Status, "COMPLETED"), s == "PENDING", s == "EXPECTED", s == "":
			running++
		case s == "SUCCESS":
			good++
		case s == "SKIPPED", s == "NEUTRAL":
		default:
			bad = append(bad, c.Name+c.Context+" did not pass")
		}
	}
	return
}

func (e *Engine) mergeHosted(ctx context.Context, t *Task, p core.Project, b baseInfo) (again bool, err error) {
	url, err := e.openPull(ctx, t, p, b)
	if err != nil {
		return false, e.refuse(ctx, t, sentence(err.Error()))
	}
	if err := e.save(t, func(t *Task, x *tx) error {
		if why := "Waiting for the pull request's own checks: " + url; t.Reason != why {
			t.PR = url
			t.move(x, system, core.Merging, why)
		}
		return nil
	}); err != nil {
		return false, err
	}
	tests, _ := e.git.run(ctx, p.Path, "ls-tree", "--name-only", t.Head, "--", ".github/workflows/")
	tell := func(bad []string) error { // a person has to know before a written reason can cover it
		return e.save(t, func(t *Task, _ *tx) error { t.HostBad = bad; return nil })
	}
	allowed := func(n string) bool { return slices.Contains(t.HostBad, n) && t.Approval.Override != "" } // seen, and answered for
	for start := time.Now(); ; {
		pr, err := e.view(ctx, p, url)
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		looks := int(time.Since(start) / e.poll)
		bad, running, good := hostChecks(pr)
		unseen := slices.DeleteFunc(slices.Clone(bad), allowed)
		silent := good+running+len(bad) == 0
		switch {
		case err != nil:
			if looks > 30 {
				return false, e.refuse(ctx, t, "GitHub could not be asked about the pull request: "+sentence(err.Error()))
			}
		case pr.merged(t.Head):
			return false, e.recordHosted(ctx, t, p, b, pr)
		case pr.State != "OPEN":
			return false, e.refuse(ctx, t, "The pull request "+url+" is closed. Open it again, then approve.")
		case pr.HeadRefOid != t.Head:
			if looks > 6 {
				return false, e.refuse(ctx, t, "The pull request holds other commits than the ones you approved.")
			}
		case len(unseen) > 0:
			if err := tell(bad); err != nil {
				return false, err
			}
			return false, e.refuse(ctx, t, "The pull request's own checks: "+oneLine(strings.Join(unseen, ", "), 300)+".")
		case running > 0:
			if time.Since(start) > 3*time.Hour {
				return false, e.refuse(ctx, t, "The pull request's own checks were still running after three hours.")
			}
		case silent && looks < 2, silent && tests != "" && looks < 60 && !allowed(noHostChecks):
			// they may be about to start
		case silent && tests != "" && !allowed(noHostChecks):
			if err := tell([]string{noHostChecks}); err != nil {
				return false, err
			}
			return false, e.refuse(ctx, t, "The project has GitHub checks, but none of them started for this pull request.")
		case pr.Mergeable == "UNKNOWN" && looks < 30:
		case pr.Mergeable == "CONFLICTING":
			if err := e.fetchBase(ctx, p, b); err == nil && e.git.tip(ctx, p.Path, b.ref) != b.tip {
				return true, nil // the next look finds the conflict and has the agent deal with it
			}
			return false, e.refuse(ctx, t, "GitHub says the pull request conflicts with "+b.name+".")
		default:
			return e.pressMerge(ctx, t, p, b)
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(e.poll):
		}
	}
}

func (e *Engine) pressMerge(ctx context.Context, t *Task, p core.Project, b baseInfo) (again bool, err error) {
	if err := e.fetchBase(ctx, p, b); err != nil {
		return false, e.refuse(ctx, t, "The remote could not be reached: "+sentence(err.Error()))
	}
	if e.git.tip(ctx, p.Path, b.ref) != b.tip {
		return true, nil // the base moved while we waited: the checks have to see that too
	}
	if why, err := e.stands(ctx, t); err != nil {
		return false, err
	} else if why != "" {
		return false, e.refuse(ctx, t, why)
	}
	if err := e.save(t, func(t *Task, _ *tx) error {
		t.Merge = &Merge{Old: b.tip, Hosted: true, At: time.Now()}
		return nil
	}); err != nil {
		return false, err
	}
	hit("merge.saved")
	safe := context.WithoutCancel(ctx)
	url := e.task(t.Spec.ID).PR
	var merr error
	for _, how := range []string{"--merge", "--squash", "--rebase"} { // whichever the repository allows
		if _, merr = e.gh(safe, p, "", "pr", "merge", url, how, "--match-head-commit="+t.Head); merr == nil || !strings.Contains(merr.Error(), "not allowed") {
			break
		}
	}
	hit("merge.done")
	pr, err := e.whatHappened(ctx, t, p, url, merr == nil)
	if err != nil {
		return false, err
	}
	if pr.merged(t.Head) {
		return false, e.recordHosted(ctx, t, p, b, pr)
	}
	why := "GitHub took the request but has not merged it yet; it may be in a merge queue. When it is merged there, approve again to record it."
	if merr != nil {
		why = "GitHub did not merge it: " + sentence(merr.Error())
	}
	return false, e.refuse(ctx, t, why)
}

// whatHappened asks GitHub about the pull request until it answers. Guessing here could lose or repeat a merge.
func (e *Engine) whatHappened(ctx context.Context, t *Task, p core.Project, url string, expectMerged bool) (pull, error) {
	for try := 0; ; try++ {
		pr, err := e.view(ctx, p, url)
		if err == nil && (pr.State == "MERGED" || !expectMerged || try > 5) {
			return pr, nil
		}
		if err != nil && try == 3 {
			e.save(t, func(t *Task, x *tx) error {
				t.move(x, system, core.Merging, "GitHub cannot be reached to find out whether the merge went through. Trying again until it answers.")
				return nil
			})
		}
		select {
		case <-ctx.Done():
			return pull{}, ctx.Err()
		case <-time.After(e.poll):
		}
	}
}

func (e *Engine) settleHosted(ctx context.Context, t *Task, p core.Project, b baseInfo) error {
	pr, err := e.whatHappened(ctx, t, p, t.PR, false)
	if err != nil {
		return err
	}
	if pr.merged(t.Head) {
		return e.recordHosted(ctx, t, p, b, pr)
	}
	return e.save(t, func(t *Task, _ *tx) error { t.Merge = nil; return nil })
}

func (e *Engine) recordHosted(ctx context.Context, t *Task, p core.Project, b baseInfo, pr pull) error {
	commit := ""
	if pr.MergeCommit != nil {
		commit = pr.MergeCommit.Oid
	}
	if err := e.save(t, func(t *Task, _ *tx) error {
		if t.Merge == nil {
			t.Merge = &Merge{Old: b.tip, Hosted: true, At: time.Now()}
		}
		return nil
	}); err != nil {
		return err
	}
	return e.landed(t, commit, b.name, "")
}

// followRemote brings the person's own copy of the base branch up to date, when that cannot disturb anything.
func (e *Engine) followRemote(ctx context.Context, t *Task, p core.Project) error {
	half := ""
	done := func(t *Task, x *tx) error {
		t.Follow, t.Followed = nil, true
		if why := t.withKept(strings.TrimSpace(t.Reason + " " + half)); why != t.Reason {
			t.Reason = why
			t.tell(x, system, why)
		}
		return nil
	}
	b, err := e.base(ctx, p, t)
	if err == nil {
		if err = e.fetchBase(ctx, p, b); err == nil {
			b, err = e.base(ctx, p, t)
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	l := e.repoLock(p)
	l.Lock()
	defer l.Unlock()
	safe := context.WithoutCancel(ctx)
	ref := "refs/heads/" + b.name
	if t.Follow != nil {
		if err := e.putRight(safe, p, ref, t.Follow, e.endOf(t.Follow), false); err != nil {
			half = halfText(t.Follow.Dir, err)
		}
	}
	if _, merr := e.mendFolder(safe, p); err == nil {
		err = merr
	}
	old, to := e.git.tip(ctx, p.Path, ref), e.git.tip(ctx, p.Path, b.ref)
	if err != nil {
		e.log.Warn("Your own copy of the branch could not be brought up to date. Run git pull there when you can.", "branch", b.name, "error", err)
	}
	if err != nil || old == "" || old == to || !e.git.contains(ctx, p.Path, to, old) {
		return e.save(t, done)
	}
	mine := b
	mine.ref = ref
	dir, why := e.openIn(ctx, p, mine)
	if why == "" {
		m := &Merge{Task: t.Spec.ID, Old: old, Commit: to, Dir: dir}
		if err := e.lookBefore(safe, m); err != nil {
			return err
		}
		if err := e.save(t, func(t *Task, _ *tx) error { t.Follow = m; return nil }); err != nil {
			return err
		}
		if why, half = e.advance(safe, p, ref, m); why == "" {
			e.syncFiles(safe, p, dir, old, to)
			// As after a git pull, or git status would speak of changes that were never pushed.
			seen := "refs/remotes/origin/" + b.name
			if was := e.git.tip(ctx, p.Path, seen); was != "" && e.git.contains(ctx, p.Path, to, was) {
				e.git.run(safe, p.Path, "update-ref", seen, to, was)
			}
		}
	}
	if why != "" {
		e.log.Info("Your own copy of the branch was left as it is.", "branch", b.name, "why", why)
	}
	return e.save(t, done)
}
