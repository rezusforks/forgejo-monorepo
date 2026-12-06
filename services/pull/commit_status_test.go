// Copyright 2024 The Gitea Authors.
// All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"testing"

	git_model "forgejo.org/models/git"
	"forgejo.org/modules/structs"

	"github.com/stretchr/testify/assert"
)

func TestMergeRequiredContextsCommitStatus(t *testing.T) {
	// Cases 1–5 predate issue #158; cases 6–11 pin the skipped contract: a
	// skipped status is "this check deliberately did not run for this head"
	// — no result. It can neither satisfy its required context nor mask a
	// sibling's real state, and a context whose every status is skipped is
	// pending, never passed. The required-contexts aggregate is the
	// mergeability decision; the display-side aggregate (no required
	// contexts, case 11) keeps the plain worst-of-all ranking untouched.
	testCases := [][]*git_model.CommitStatus{
		{
			{Context: "Build 1", State: structs.CommitStatusSuccess},
			{Context: "Build 2", State: structs.CommitStatusSuccess},
			{Context: "Build 3", State: structs.CommitStatusSuccess},
		},
		{
			{Context: "Build 1", State: structs.CommitStatusSuccess},
			{Context: "Build 2", State: structs.CommitStatusPending},
			{Context: "Build 2t", State: structs.CommitStatusSuccess},
		},
		{
			{Context: "Build 1", State: structs.CommitStatusSuccess},
			{Context: "Build 2", State: structs.CommitStatusSuccess},
			{Context: "Build 2t", State: structs.CommitStatusFailure},
		},
		{
			{Context: "Build 1", State: structs.CommitStatusSuccess},
			{Context: "Build 2", State: structs.CommitStatusSuccess},
			{Context: "Build 2t", State: structs.CommitStatusSuccess},
		},
		{
			{Context: "Build 1", State: structs.CommitStatusSuccess},
			{Context: "Build 2", State: structs.CommitStatusSuccess},
			{Context: "Build 2t", State: structs.CommitStatusSuccess},
		},
		// #158: the required tier skipped on this head — the exact repro:
		// X green on the last head, the new head skipped the re-trigger, X
		// reports "skipped" and the head must NOT read mergeable.
		{
			{Context: "X", State: structs.CommitStatusSuccess},
			{Context: "Y", State: structs.CommitStatusSkipped},
		},
		{
			{Context: "X", State: structs.CommitStatusSuccess},
			{Context: "Y", State: structs.CommitStatusSkipped},
			{Context: "Y", State: structs.CommitStatusSuccess},
		},
		{
			{Context: "X", State: structs.CommitStatusSkipped},
		},
		{
			{Context: "X", State: structs.CommitStatusFailure},
			{Context: "X", State: structs.CommitStatusSkipped},
		},
		{
			{Context: "X", State: structs.CommitStatusSkipped},
			{Context: "Z", State: structs.CommitStatusSuccess},
		},
		{
			{Context: "X", State: structs.CommitStatusSkipped},
			{Context: "Z", State: structs.CommitStatusSuccess},
		},
	}
	testCasesRequiredContexts := [][]string{
		{"Build*"},
		{"Build*", "Build 2t*"},
		{"Build*", "Build 2t*"},
		{"Build*", "Build 2t*", "Build 3*"},
		{"Build*", "Build *", "Build 2t*", "Build 1*"},
		{"X", "Y"},
		{"X", "Y"},
		{"X"},
		{"X"},
		{"X"},
		{},
	}

	testCasesExpected := []structs.CommitStatusState{
		structs.CommitStatusSuccess,
		structs.CommitStatusPending,
		structs.CommitStatusFailure,
		structs.CommitStatusPending,
		structs.CommitStatusSuccess,
		structs.CommitStatusPending,
		structs.CommitStatusSuccess,
		structs.CommitStatusPending,
		structs.CommitStatusFailure,
		structs.CommitStatusPending,
		structs.CommitStatusSuccess,
	}

	for i, commitStatuses := range testCases {
		assert.Equal(t, testCasesExpected[i], MergeRequiredContextsCommitStatus(commitStatuses, testCasesRequiredContexts[i]), "Test case %d failed", i+1)
	}
}
