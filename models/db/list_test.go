// Copyright 2023 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package db_test

import (
	"testing"

	"forgejo.org/models/db"
	repo_model "forgejo.org/models/repo"
	"forgejo.org/models/unittest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

type mockListOptions struct {
	db.ListOptions
}

func (opts mockListOptions) IsListAll() bool {
	return true
}

func (opts mockListOptions) ToConds() builder.Cond {
	return builder.NewCond()
}

// pagedMockListOptions is mockListOptions without the ListAll override, so
// pagination applies — the shape the API handlers pass (GetListOptions leaves
// Page at 0 when the request carries no `page`).
type pagedMockListOptions struct {
	db.ListOptions
}

func (opts pagedMockListOptions) ToConds() builder.Cond {
	return builder.NewCond()
}

// TestFindAndCountPaginatesWithoutPage pins the pair's parity: Find normalizes
// an absent page (0) to the first page and applies LIMIT; FindAndCount must do
// the same, or every paginated listing that omits `page` returns the whole
// matched set (forgejo-monorepo#164: GET .../actions/runs?status=cancelled&limit=1
// returned 3943 runs, ~66MB). The count half stays the unbounded total — the
// pager needs it.
func TestFindAndCountPaginatesWithoutPage(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	xe, err := unittest.GetXORMEngine()
	require.NoError(t, err)
	require.NoError(t, xe.Sync(&repo_model.RepoUnit{}))

	var repoUnitCount int
	_, err = db.GetEngine(db.DefaultContext).SQL("SELECT COUNT(*) FROM repo_unit").Get(&repoUnitCount)
	require.NoError(t, err)
	require.Greater(t, repoUnitCount, 1)

	for _, page := range []int{0, 1} {
		opts := pagedMockListOptions{db.ListOptions{Page: page, PageSize: 1}}

		found, err := db.Find[repo_model.RepoUnit](db.DefaultContext, opts)
		require.NoError(t, err)
		assert.Len(t, found, 1, "Find must paginate when page=%d", page)

		paged, count, err := db.FindAndCount[repo_model.RepoUnit](db.DefaultContext, opts)
		require.NoError(t, err)
		assert.Len(t, paged, 1, "FindAndCount must paginate when page=%d, like Find", page)
		assert.EqualValues(t, repoUnitCount, count, "the count half stays the total when page=%d", page)
	}
}

func TestFind(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	xe, err := unittest.GetXORMEngine()
	require.NoError(t, err)
	require.NoError(t, xe.Sync(&repo_model.RepoUnit{}))

	var repoUnitCount int
	_, err = db.GetEngine(db.DefaultContext).SQL("SELECT COUNT(*) FROM repo_unit").Get(&repoUnitCount)
	require.NoError(t, err)
	assert.NotEmpty(t, repoUnitCount)

	opts := mockListOptions{}
	repoUnits, err := db.Find[repo_model.RepoUnit](db.DefaultContext, opts)
	require.NoError(t, err)
	assert.Len(t, repoUnits, repoUnitCount)

	cnt, err := db.Count[repo_model.RepoUnit](db.DefaultContext, opts)
	require.NoError(t, err)
	assert.EqualValues(t, repoUnitCount, cnt)

	repoUnits, newCnt, err := db.FindAndCount[repo_model.RepoUnit](db.DefaultContext, opts)
	require.NoError(t, err)
	assert.Equal(t, cnt, newCnt)
	assert.Len(t, repoUnits, repoUnitCount)
}
