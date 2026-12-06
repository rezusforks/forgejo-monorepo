// Copyright 2026 The Forgejo Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	git "forgejo.org/modules/git"
	api "forgejo.org/modules/structs"
	webhook_module "forgejo.org/modules/webhook"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// buildPullRequestDiffRepo creates a repository whose base branch has one commit and whose PR head branch adds or
// changes exactly the given files, and returns the head commit and the merge base (the base commit).
func buildPullRequestDiffRepo(t *testing.T, changedFiles map[string][]byte) (*git.Repository, *git.Commit, string) {
	t.Helper()
	require.NoError(t, git.InitSimple(t.Context()))

	committer := git.Signature{
		Email: "jane@example.com",
		Name:  "Jane",
		When:  time.Now(),
	}
	repoHome := t.TempDir()

	require.NoError(t, os.WriteFile(filepath.Join(repoHome, "README.md"), []byte("My project"), 0o644))
	require.NoError(t, git.InitRepository(t.Context(), repoHome, false, git.Sha1ObjectFormat.Name()))
	require.NoError(t, git.AddChanges(repoHome, true))
	require.NoError(t, git.CommitChanges(repoHome, git.CommitChangesOptions{Message: "base", Committer: &committer}))

	gitRepo, err := git.OpenRepository(t.Context(), repoHome)
	require.NoError(t, err)
	t.Cleanup(func() { _ = gitRepo.Close() })

	headBranch, err := gitRepo.GetHEADBranch()
	require.NoError(t, err)
	baseCommitID, err := gitRepo.GetBranchCommitID(headBranch.Name)
	require.NoError(t, err)

	// The PR head: exactly the given files changed, nothing else.
	require.NoError(t, git.NewCommand(t.Context(), "checkout", "-b", "pr").Run(&git.RunOpts{Dir: repoHome}))
	for path, content := range changedFiles {
		require.NoError(t, os.MkdirAll(filepath.Join(repoHome, filepath.Dir(path)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(repoHome, path), content, 0o644))
	}
	require.NoError(t, git.AddChanges(repoHome, true))
	require.NoError(t, git.CommitChanges(repoHome, git.CommitChangesOptions{Message: "pr change", Committer: &committer}))

	headCommitID, err := gitRepo.GetBranchCommitID("pr")
	require.NoError(t, err)
	headCommit, err := gitRepo.GetCommit(headCommitID)
	require.NoError(t, err)

	return gitRepo, headCommit, baseCommitID
}

// The negative control for #142: a `pull_request` workflow with `types` and `paths` must not fire for a PR whose
// diff touches none of the listed paths, and must fire for one that touches a listed path.
func TestActionsWorkflowsPullRequestPathsFilter(t *testing.T) {
	yamlOn := "on:\n  pull_request:\n    types: [opened, synchronize, reopened]\n    paths:\n      - src/engine/*.zig\n      - tools/expert-map-parity.sh\n"

	prPayload := func() *api.PullRequestPayload {
		return &api.PullRequestPayload{
			Action: api.HookIssueSynchronized,
			PullRequest: &api.PullRequest{
				Base: &api.PRBranchInfo{Ref: "main"},
			},
		}
	}

	evts, err := GetEventsFromContent([]byte(yamlOn))
	require.NoError(t, err)
	require.Len(t, evts, 1)

	t.Run("PR touching none of the paths does not fire", func(t *testing.T) {
		gitRepo, headCommit, mergeBase := buildPullRequestDiffRepo(t, map[string][]byte{
			"tools/perf-checkpoint.sh": []byte("echo perf"),
		})

		payload := prPayload()
		payload.PullRequest.MergeBase = mergeBase

		assert.False(t, detectMatched(gitRepo, headCommit, webhook_module.HookEventPullRequestSync, payload, evts[0]))
	})

	t.Run("PR touching a listed path fires", func(t *testing.T) {
		gitRepo, headCommit, mergeBase := buildPullRequestDiffRepo(t, map[string][]byte{
			"src/engine/expert_residency.zig": []byte("pub fn residency() void {}"),
		})

		payload := prPayload()
		payload.PullRequest.MergeBase = mergeBase

		assert.True(t, detectMatched(gitRepo, headCommit, webhook_module.HookEventPullRequestSync, payload, evts[0]))
	})

	t.Run("PR touching a paths-ignore listed path does not fire", func(t *testing.T) {
		ignoreEvts, err := GetEventsFromContent([]byte("on:\n  pull_request:\n    types: [synchronize]\n    paths-ignore:\n      - docs/**\n"))
		require.NoError(t, err)
		require.Len(t, ignoreEvts, 1)

		gitRepo, headCommit, mergeBase := buildPullRequestDiffRepo(t, map[string][]byte{
			"docs/guide.md": []byte("# guide"),
		})

		payload := prPayload()
		payload.PullRequest.MergeBase = mergeBase

		assert.False(t, detectMatched(gitRepo, headCommit, webhook_module.HookEventPullRequestSync, payload, ignoreEvts[0]))
	})
}
