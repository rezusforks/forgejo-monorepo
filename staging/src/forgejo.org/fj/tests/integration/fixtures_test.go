package integration

// The fixture graph — the entities the generated API parity tests
// (zz_generated_integration_test.go) resolve their path values against.
//
// The generator's rule table names each path param a fixtureSet field and the
// entity the seed must create (a fxNeeds bit). A fixture set is one seeded
// namespace: a repo, an org, a disposable user, or root's own sub-entities —
// with every entity created lazily on first use and memoized, so a set seeds
// only what an operation's path actually references. Implications are encoded
// once (a review comment implies a review implies a pull implies a repo).
//
// Two shapes exist: the shared graph (fxShared — every entity, seeded once per
// process, used by reads) and a clone (fxClone — a fresh namespace carrying
// only the requested entities, used per side for mutations so the raw probe
// and the CLI start from identical state). Everything is created through the
// API directly, never through the CLI under test.

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"
)

// fxNeeds is a bitset of fixture entities; the generated cases spell them as
// Go identifiers, so a name that drifts fails the build.
type fxNeeds uint64

const (
	fxRepo fxNeeds = 1 << iota
	fxIssue
	fxComment
	fxIssueAsset
	fxCommentAsset
	fxTime
	fxLabel
	fxMilestone
	fxProject
	fxProjectIssue
	fxPull
	fxReview
	fxReviewComment
	fxRelease
	fxAsset
	fxStatus
	fxHook
	fxVariable
	fxSecret
	fxTopic
	fxWiki
	fxBranchProtection
	fxTagProtection
	fxWorkflow
	fxDeployKey
	fxNote
	fxBlob
	fxPRBranch
	fxUserRepo
	fxOrg
	fxOrgRepo
	fxTeam
	fxTeamRepo
	fxOrgHook
	fxOrgLabel
	fxOrgVariable
	fxOrgSecret
	fxMember
	fxCollab
	fxFollowing
	fxStarring
	fxUser
	fxUserKey
	fxSelfKey
	fxSelfOAuth
	fxSelfHook
	fxSelfVariable
	fxSelfSecret
	fxAdminHook
)

// fxAll is every entity: the shared graph's request.
const fxAll = fxRepo | fxIssue | fxComment | fxIssueAsset | fxCommentAsset | fxTime | fxLabel |
	fxMilestone | fxProject | fxProjectIssue | fxPull | fxReview | fxReviewComment | fxRelease | fxAsset | fxStatus | fxHook |
	fxVariable | fxSecret | fxTopic | fxWiki | fxBranchProtection | fxTagProtection | fxWorkflow |
	fxDeployKey | fxNote | fxBlob | fxPRBranch | fxUserRepo | fxOrg | fxOrgRepo | fxTeam | fxTeamRepo | fxOrgHook |
	fxOrgLabel | fxOrgVariable | fxOrgSecret | fxMember | fxCollab | fxFollowing | fxStarring | fxUser | fxUserKey | fxSelfKey |
	fxSelfOAuth | fxSelfHook | fxSelfVariable | fxSelfSecret | fxAdminHook

// fxOrder seeds in dependency order: an entity's seeder may call ensure for
// what it implies, and memoization (done) makes that idempotent.
var fxOrder = []fxNeeds{
	fxRepo, fxIssue, fxComment, fxIssueAsset, fxCommentAsset, fxTime, fxLabel, fxMilestone,
	fxProject, fxProjectIssue, fxPull, fxReview, fxReviewComment, fxRelease, fxAsset, fxStatus, fxHook, fxVariable, fxSecret,
	fxTopic, fxWiki, fxBranchProtection, fxTagProtection, fxWorkflow, fxDeployKey, fxNote,
	fxBlob, fxPRBranch, fxUserRepo, fxOrg, fxOrgRepo, fxTeam, fxTeamRepo, fxOrgHook, fxOrgLabel, fxOrgVariable, fxOrgSecret,
	fxMember, fxCollab, fxFollowing, fxStarring, fxUser, fxUserKey, fxSelfKey, fxSelfOAuth, fxSelfHook, fxSelfVariable,
	fxSelfSecret, fxAdminHook,
}

// fixtureSet holds one seeded namespace. Field names are the contract with
// the generator's rule table — the generated file pins every referenced field
// at compile time (var _fxFields).
type fixtureSet struct {
	done fxNeeds

	// repo namespace
	Owner, Repo                                             string
	RepoID                                                  int64
	Branch                                                  string // "main"
	SHA, BlobSHA                                            string
	IssueIndex, PullIndex                                   int64
	CommentID, ReviewID, ReviewCommentID                    int64
	IssueAssetID, CommentAssetID, TimeID                    int64
	LabelID, MilestoneID                                    int64
	ProjectID                                               int64
	ReleaseID, AssetID                                      int64
	Tag                                                     string // created by the release
	HookID, DeployKeyID, TagProtID                          int64
	Variable, Secret, Topic, WikiPage, BPRule, WorkflowFile string
	RunID, RunIndex, JobID                                  int64
	PRBranch                                                string // a branch with a commit ahead of main (fxPRBranch)
	PRTitle                                                 string
	// seeded text the polished-command tests read by name (generator: fxNamedFields)
	IssueTitle, MilestoneTitle, ProjectTitle, CommentBody, StatusDescription string

	// org namespace
	Org, OrgRepo                  string
	TeamID, OrgHookID, OrgLabelID int64
	OrgVariable, OrgSecret        string

	// users: the global secondary user (member/collaborator/target), a
	// disposable user for /users/{username} mutations, and root's own
	// sub-entities (self scope).
	Member                           string
	User                             string
	UserRepo                         string // the user's one repo (fxUserRepo)
	UserSSHKeyID                     int64
	SSHKeyID, OAuthAppID, UserHookID int64
	UserVariable, UserSecret         string
	AdminHookID                      int64

	// constants the rule table maps literal path params to
	Filepath, EditorConfigPath, DiffType, Position, Archive, BaseHead, RefPath, License string
}

func newFixtureSet(t *testing.T) *fixtureSet {
	t.Helper()
	return &fixtureSet{
		Owner: testUser(), Branch: "main", PRBranch: "pr-branch",
		Member:   fxSecondaryUser(t),
		Filepath: "README.md", EditorConfigPath: ".editorconfig", DiffType: "diff", Position: "1", Archive: "main.zip",
		BaseHead: "main...pr-branch", RefPath: "heads/main", License: "MIT",
		Topic: "fj-topic", WikiPage: "FxPage",
		Variable: "FX_VAR", Secret: "FX_SECRET", BPRule: "fx-rule", WorkflowFile: "fx.yml",
		OrgVariable: "FX_OVAR", OrgSecret: "FX_OSECRET",
	}
}

var (
	fxSharedOnce sync.Once
	fxSharedSet  *fixtureSet
	fxSharedErr  string
)

// fxShared returns the shared graph: every entity, seeded once per process.
// A seed failure is recorded and fails every caller — never a half-seeded set.
func fxShared(t *testing.T) *fixtureSet {
	t.Helper()
	fxSharedOnce.Do(func() {
		defer func() {
			if r := recover(); r != nil {
				fxSharedErr, fxSharedSet = fmt.Sprint(r), nil
			}
		}()
		fxSharedSet = newFixtureSet(t)
		fxSharedSet.ensure(t, fxAll)
	})
	if fxSharedErr != "" {
		t.Fatalf("shared fixture graph could not be seeded: %s", fxSharedErr)
	}
	return fxSharedSet
}

// fxClone seeds a fresh namespace carrying only the requested entities.
func fxClone(t *testing.T, needs fxNeeds) *fixtureSet {
	t.Helper()
	// recover BEFORE anything seeds: every seed failure panics and this is
	// what turns it into a failure of this case instead of the process
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("fixture clone: %s", r)
		}
	}()
	f := newFixtureSet(t)
	f.ensure(t, needs)
	return f
}

func (f *fixtureSet) ensure(t *testing.T, needs ...fxNeeds) {
	t.Helper()
	var want fxNeeds
	for _, n := range needs {
		want |= n
	}
	for _, n := range fxOrder {
		if want&n == 0 || f.done&n != 0 {
			continue
		}
		f.done |= n // before seeding: seeders call ensure for what they imply
		f.seed(t, n)
	}
}

// waitForMergeable blocks until the pull request settles as mergeable across
// a window. The server checks mergeability asynchronously ("405 Please try
// again later" until the PR's status is Mergeable), and a late push-event
// handler for one of the commits above can queue a re-check that flips a
// settled PR back to Checking. So the fixture waits for the state to be
// STABLE — mergeable across a window — not merely once true.
func (f *fixtureSet) waitForMergeable(t *testing.T, r string, pull int64) {
	t.Helper()
	deadline, since := time.Now().Add(20*time.Second), time.Time{}
	for settled := 0; settled < 2; {
		_, pr := f.call(t, "GET", fmt.Sprintf("%s/pulls/%d", r, pull), nil)
		if mergeable, _ := pr["mergeable"].(bool); mergeable {
			if settled++; settled == 1 {
				since = time.Now()
			} else if time.Since(since) < time.Second {
				settled = 1
			}
		} else {
			settled = 0
		}
		if time.Now().After(deadline) {
			panic("fixture: the pull request never settled into a mergeable state")
		}
		time.Sleep(400 * time.Millisecond)
	}
}

// value resolves a rule-table field name (int64 or string) to its path value.
func (f *fixtureSet) value(t *testing.T, field string) string {
	t.Helper()
	v := reflect.ValueOf(f).Elem().FieldByName(field)
	if !v.IsValid() {
		t.Fatalf("fixtureSet has no field %q — the generator's rule table names an unknown field", field)
	}
	if v.Kind() == reflect.Int64 {
		return strconv.FormatInt(v.Int(), 10)
	}
	return v.String()
}

// call performs one authenticated JSON request and fails on any non-2xx.
// body may be nil, a Go value, or json.RawMessage for a literal payload.
func (f *fixtureSet) call(t *testing.T, method, path string, body any) (int, map[string]any) {
	t.Helper()
	status, out := apiJSON(t, method, path, body)
	if status >= 300 {
		// panic, not Fatalf: the shared graph is seeded inside a sync.Once,
		// where a Goexit would leave every later test on a half-seeded set.
		panic(fmt.Sprintf("fixture %s %s: status %d: %s", method, path, status, out))
	}
	var m map[string]any
	if out != "" && out[0] == '{' {
		_ = json.Unmarshal([]byte(out), &m)
	}
	return status, m
}

// list is call for endpoints that answer a JSON array.
func (f *fixtureSet) list(t *testing.T, path string) []map[string]any {
	t.Helper()
	status, out := apiJSON(t, "GET", path, nil)
	if status >= 300 {
		panic(fmt.Sprintf("fixture GET %s: status %d: %s", path, status, out))
	}
	var l []map[string]any
	_ = json.Unmarshal([]byte(out), &l)
	return l
}

// upload posts a small file as multipart/form-data — the attachment
// endpoints (issue, comment and release assets) reject any other content
// type with a 500. The response is the created attachment.
func (f *fixtureSet) upload(t *testing.T, path string) map[string]any {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", `form-data; name="attachment"; filename="fx-asset.txt"`)
	h.Set("Content-Type", "text/plain")
	part, err := w.CreatePart(h)
	if err != nil {
		panic(fmt.Sprintf("fixture: multipart part: %v", err))
	}
	_, _ = part.Write([]byte("hello asset"))
	_ = w.Close()
	req, err := http.NewRequest("POST", testURL()+"/api/v1"+path+"?name=fx-asset.txt", &buf)
	if err != nil {
		panic(fmt.Sprintf("fixture: build upload: %v", err))
	}
	req.Header.Set("Authorization", "token "+testToken())
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, err := probeClient.Do(req)
	if err != nil {
		panic(fmt.Sprintf("fixture: upload %s: %v", path, err))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		panic(fmt.Sprintf("fixture POST %s: status %d: %s", path, resp.StatusCode, body))
	}
	var m map[string]any
	_ = json.Unmarshal(body, &m)
	return m
}

func id(m map[string]any, key string) int64 {
	if v, ok := m[key].(float64); ok {
		return int64(v)
	}
	return 0
}

// repoPath is the repo namespace's API path; it seeds the repo on first use
// (ensure is memoized), so callers never depend on seeding order.
func (f *fixtureSet) repoPath(t *testing.T) string {
	t.Helper()
	f.ensure(t, fxRepo)
	return "/repos/" + f.Owner + "/" + f.Repo
}

// seed creates one entity; names must be unique per instance, so clones
// derive theirs from the process-wide uniqueRepoName counter.
func (f *fixtureSet) seed(t *testing.T, n fxNeeds) {
	t.Helper()
	switch n {
	case fxRepo:
		f.Repo = uniqueRepoName("fx")
		createTestRepo(t, f.Repo)
		r := "/repos/" + f.Owner + "/" + f.Repo
		_, repo := f.call(t, "GET", r, nil)
		f.RepoID = id(repo, "id")
		_, br := f.call(t, "GET", r+"/branches/main", nil)
		f.SHA, _ = br["commit"].(map[string]any)["id"].(string)
		// every repo carries an .editorconfig so the editorconfig endpoint
		// has a file to read (and a second commit for sha-based reads)
		createFileOnBranch(t, f.Repo, ".editorconfig", "main", "", "root = true\n")
		_, br = f.call(t, "GET", r+"/branches/main", nil)
		f.SHA, _ = br["commit"].(map[string]any)["id"].(string)
	case fxIssue:
		_, m := f.call(t, "POST", f.repoPath(t)+"/issues", map[string]any{"title": "fx issue"})
		f.IssueIndex, f.IssueTitle = id(m, "number"), "fx issue"
	case fxComment:
		f.ensure(t, fxIssue)
		_, m := f.call(t, "POST", fmt.Sprintf("%s/issues/%d/comments", f.repoPath(t), f.IssueIndex), map[string]any{"body": "fx comment"})
		f.CommentID, f.CommentBody = id(m, "id"), "fx comment"
	case fxIssueAsset:
		f.ensure(t, fxIssue)
		m := f.upload(t, fmt.Sprintf("%s/issues/%d/assets", f.repoPath(t), f.IssueIndex))
		f.IssueAssetID = id(m, "id")
	case fxCommentAsset:
		f.ensure(t, fxComment)
		m := f.upload(t, fmt.Sprintf("%s/issues/comments/%d/assets", f.repoPath(t), f.CommentID))
		f.CommentAssetID = id(m, "id")
	case fxTime:
		f.ensure(t, fxIssue)
		status, out := apiJSON(t, "POST", fmt.Sprintf("%s/issues/%d/times", f.repoPath(t), f.IssueIndex), map[string]any{"time": 60})
		if status >= 300 {
			panic(fmt.Sprintf("fixture POST times: status %d: %s", status, out))
		}
		var m map[string]any // the server answers the created time as one object
		if err := json.Unmarshal([]byte(out), &m); err != nil || id(m, "id") == 0 {
			panic(fmt.Sprintf("fixture POST times: no tracked time returned: %s", out))
		}
		f.TimeID = id(m, "id")
	case fxLabel:
		_, m := f.call(t, "POST", f.repoPath(t)+"/labels", map[string]any{"name": "fx-label", "color": "#00aabb"})
		f.LabelID = id(m, "id")
	case fxMilestone:
		_, m := f.call(t, "POST", f.repoPath(t)+"/milestones", map[string]any{"title": "fx-milestone"})
		f.MilestoneID, f.MilestoneTitle = id(m, "id"), "fx-milestone"
	case fxProject:
		_, m := f.call(t, "POST", f.repoPath(t)+"/projects", map[string]any{"title": "fx-project", "description": "the fixture project"})
		f.ProjectID, f.ProjectTitle = id(m, "id"), "fx-project"
	case fxProjectIssue:
		// project + its fixture issue LINKED: what `project list-issues` lists.
		// The link is the content — `project add-issue` seeds the link itself.
		f.ensure(t, fxProject)
		f.ensure(t, fxIssue)
		f.call(t, "POST", fmt.Sprintf("%s/projects/%d/issues", f.repoPath(t), f.ProjectID), map[string]any{"issue_id": f.IssueIndex})
	case fxPRBranch:
		// a branch one commit ahead of main and no PR — what `pr create` opens
		f.repoPath(t)
		createFileOnBranch(t, f.Repo, "pr-seed.md", "main", f.PRBranch, "seed")
	case fxPull:
		f.ensure(t, fxPRBranch)
		r := f.repoPath(t)
		_, m := f.call(t, "POST", r+"/pulls", map[string]any{"title": "fx pr", "head": f.PRBranch, "base": "main"})
		f.PullIndex, f.PRTitle = id(m, "number"), "fx pr"
		f.waitForMergeable(t, r, f.PullIndex)
	case fxReview:
		f.ensure(t, fxPull)
		_, m := f.call(t, "POST", fmt.Sprintf("%s/pulls/%d/reviews", f.repoPath(t), f.PullIndex), map[string]any{
			"body":     "fx review", // no event: a PENDING review, so `review submit` has something to submit
			"comments": []map[string]any{{"path": "README.md", "new_position": 1, "body": "fx review comment"}},
		})
		f.ReviewID = id(m, "id")
	case fxReviewComment:
		f.ensure(t, fxReview)
		l := f.list(t, fmt.Sprintf("%s/pulls/%d/reviews/%d/comments", f.repoPath(t), f.PullIndex, f.ReviewID))
		if len(l) == 0 {
			panic("fixture: the review carried no comment")
		}
		f.ReviewCommentID = id(l[0], "id")
	case fxRelease:
		_, m := f.call(t, "POST", f.repoPath(t)+"/releases", map[string]any{"tag_name": "fx-tag", "name": "fx release", "target_commitish": "main"})
		f.ReleaseID = id(m, "id")
		f.Tag = "fx-tag"
	case fxAsset:
		f.ensure(t, fxRelease)
		m := f.upload(t, fmt.Sprintf("%s/releases/%d/assets", f.repoPath(t), f.ReleaseID))
		f.AssetID = id(m, "id")
	case fxStatus:
		f.call(t, "POST", f.repoPath(t)+"/statuses/"+f.SHA, map[string]any{"state": "success", "description": "fx status"})
		f.StatusDescription = "fx status"
	case fxHook:
		_, m := f.call(t, "POST", f.repoPath(t)+"/hooks", hookOption("http://example.com/h"))
		f.HookID = id(m, "id")
	case fxVariable:
		f.call(t, "POST", f.repoPath(t)+"/actions/variables/"+f.Variable, map[string]any{"value": "x"})
	case fxSecret:
		f.call(t, "PUT", f.repoPath(t)+"/actions/secrets/"+f.Secret, map[string]any{"data": "s3cret"})
	case fxTopic:
		f.call(t, "PUT", f.repoPath(t)+"/topics", map[string]any{"topics": []string{f.Topic}})
	case fxWiki:
		f.ensure(t, fxRepo)
		createWikiPage(t, f.Repo, f.WikiPage, "fx wiki")
	case fxBranchProtection:
		f.call(t, "POST", f.repoPath(t)+"/branch_protections", map[string]any{"rule_name": f.BPRule, "enable_push": false})
	case fxTagProtection:
		_, m := f.call(t, "POST", f.repoPath(t)+"/tag_protections", map[string]any{"name_pattern": "fx-*", "whitelist_usernames": []string{f.Owner}})
		f.TagProtID = id(m, "id")
	case fxWorkflow:
		// a push to .forgejo/workflows creates a run (waiting for a runner)
		// and its job — the ids the actions run/job endpoints need.
		r := f.repoPath(t)
		createFileOnBranch(t, f.Repo, ".forgejo/workflows/"+f.WorkflowFile, "main", "", fxWorkflowFile)
		deadline := time.Now().Add(20 * time.Second)
		for {
			// the runs endpoint answers {workflow_runs: [...]} — the newest
			// run is what the push just created
			_, page := f.call(t, "GET", r+"/actions/runs", nil)
			l, _ := page["workflow_runs"].([]any)
			if len(l) > 0 {
				run, _ := l[len(l)-1].(map[string]any)
				f.RunID, f.RunIndex = id(run, "id"), id(run, "index_in_repo")
				break
			}
			if time.Now().After(deadline) {
				panic("fixture: no workflow run appeared after pushing a workflow")
			}
			time.Sleep(500 * time.Millisecond)
		}
		if jobs := f.list(t, fmt.Sprintf("%s/actions/runs/%d/jobs", r, f.RunID)); len(jobs) > 0 {
			f.JobID = id(jobs[0], "id")
		}
		// With no runner the job never starts; cancelling completes the run
		// (deletable, rerunnable) while leaving its log absent — one stable
		// state instead of a wait that only a 500 ends.
		f.call(t, "POST", fmt.Sprintf("%s/actions/runs/%d/cancel", r, f.RunID), nil)
	case fxDeployKey:
		_, m := f.call(t, "POST", f.repoPath(t)+"/keys", map[string]any{"title": "fx-deploy", "key": newSSHKey(t), "read_only": true})
		f.DeployKeyID = id(m, "id")
	case fxNote:
		f.call(t, "POST", f.repoPath(t)+"/git/notes/"+f.SHA, map[string]any{"message": "fx note"})
	case fxBlob:
		_, m := f.call(t, "GET", f.repoPath(t)+"/contents/README.md", nil)
		f.BlobSHA, _ = m["sha"].(string)
	case fxOrg:
		// a profile too, so the views that render optional lines have them
		f.Org = uniqueRepoName("fx-org")
		f.call(t, "POST", "/orgs", map[string]any{
			"username": f.Org, "visibility": "public",
			"full_name": "fx org", "description": "fx org description", "website": "https://example.com/" + f.Org,
		})
	case fxOrgRepo:
		f.ensure(t, fxOrg)
		f.OrgRepo = uniqueRepoName("fx-orgrepo")
		f.call(t, "POST", "/orgs/"+f.Org+"/repos", map[string]any{"name": f.OrgRepo, "private": true, "auto_init": true})
	case fxTeam:
		f.ensure(t, fxOrg)
		// units are mandatory server-side (a team without them is a 500)
		_, m := f.call(t, "POST", "/orgs/"+f.Org+"/teams", map[string]any{
			"name": "fx-team", "permission": "read", "units": []string{"repo.code", "repo.issues", "repo.pulls"},
		})
		f.TeamID = id(m, "id")
	case fxTeamRepo:
		// a team only reaches ORG-owned repos; the fixture team gets the org's
		f.ensure(t, fxTeam, fxOrgRepo)
		f.call(t, "PUT", fmt.Sprintf("/teams/%d/repos/%s/%s", f.TeamID, f.Org, f.OrgRepo), nil)
	case fxFollowing:
		f.call(t, "PUT", "/user/following/"+f.Member, nil)
	case fxStarring:
		f.repoPath(t)
		f.call(t, "PUT", fmt.Sprintf("/user/starred/%s/%s", f.Owner, f.Repo), nil)
	case fxOrgHook:
		f.ensure(t, fxOrg)
		_, m := f.call(t, "POST", "/orgs/"+f.Org+"/hooks", hookOption("http://example.com/o"))
		f.OrgHookID = id(m, "id")
	case fxOrgLabel:
		f.ensure(t, fxOrg)
		_, m := f.call(t, "POST", "/orgs/"+f.Org+"/labels", map[string]any{"name": "fx-olabel", "color": "#112233"})
		f.OrgLabelID = id(m, "id")
	case fxOrgVariable:
		f.ensure(t, fxOrg)
		f.call(t, "POST", "/orgs/"+f.Org+"/actions/variables/"+f.OrgVariable, map[string]any{"value": "x"})
	case fxOrgSecret:
		f.ensure(t, fxOrg)
		f.call(t, "PUT", "/orgs/"+f.Org+"/actions/secrets/"+f.OrgSecret, map[string]any{"data": "s"})
	case fxMember:
		// Forgejo adds org members through teams — there is no
		// PUT /orgs/{org}/members/{username}; the membership is what the
		// member endpoints read, the team is how it is created.
		f.ensure(t, fxTeam)
		f.call(t, "PUT", fmt.Sprintf("/teams/%d/members/%s", f.TeamID, f.Member), nil)
	case fxCollab:
		f.call(t, "PUT", f.repoPath(t)+"/collaborators/"+f.Member, map[string]any{"permission": "read"})
	case fxUser:
		f.User = uniqueRepoName("fx-user")
		f.call(t, "POST", "/admin/users", map[string]any{
			"username": f.User, "email": f.User + "@example.com", "password": fxUserPassword, "must_change_password": false,
		})
	case fxUserRepo:
		// the user's one repo — `user repos` renders exactly this row
		f.ensure(t, fxUser)
		f.UserRepo = uniqueRepoName("fx-userrepo")
		f.call(t, "POST", "/admin/users/"+f.User+"/repos", map[string]any{"name": f.UserRepo, "private": true})
	case fxUserKey:
		f.ensure(t, fxUser)
		_, m := f.call(t, "POST", "/admin/users/"+f.User+"/keys", map[string]any{"title": "fx-key", "key": newSSHKey(t)})
		f.UserSSHKeyID = id(m, "id")
	case fxSelfKey:
		_, m := f.call(t, "POST", "/user/keys", map[string]any{"title": uniqueRepoName("fx-key"), "key": newSSHKey(t)})
		f.SSHKeyID = id(m, "id")
	case fxSelfOAuth:
		_, m := f.call(t, "POST", "/user/applications/oauth2", map[string]any{
			"name": uniqueRepoName("fx-oauth"), "redirect_uris": []string{"http://localhost/callback"},
		})
		f.OAuthAppID = id(m, "id")
	case fxSelfHook:
		_, m := f.call(t, "POST", "/user/hooks", hookOption("http://example.com/u"))
		f.UserHookID = id(m, "id")
	case fxSelfVariable:
		f.UserVariable = fmt.Sprintf("FXUV_%d_%d", repoNonce, fxN())
		f.call(t, "POST", "/user/actions/variables/"+f.UserVariable, map[string]any{"value": "x"})
	case fxSelfSecret:
		f.UserSecret = fmt.Sprintf("FXUS_%d_%d", repoNonce, fxN())
		f.call(t, "PUT", "/user/actions/secrets/"+f.UserSecret, map[string]any{"data": "s"})
	case fxAdminHook:
		_, m := f.call(t, "POST", "/admin/hooks", hookOption("http://example.com/a"))
		f.AdminHookID = id(m, "id")
	}
}

const (
	fxUserPassword = "FxPassw0rd!xyz"
	// fxWorkflow is a minimal workflow: the run it creates waits for a runner
	// forever, which is exactly the stable state the run/job fixtures need.
	fxWorkflowFile = "on: [push]\njobs:\n  fx:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo fx\n"
)

// fxN is a process-unique decimal suffix for names that may not contain dashes.
func fxN() int {
	repoCounter++
	return repoCounter
}

func hookOption(url string) map[string]any {
	return map[string]any{
		"type": "forgejo", "active": false, "events": []string{"push"},
		"config": map[string]any{"url": url, "content_type": "json"},
	}
}

// newSSHKey mints a fresh ed25519 key in authorized_keys format — the SSH
// wire encoding of (string "ssh-ed25519", string pubkey) in base64. SSH keys
// are unique per instance, so seeded keys cannot be constants.
func newSSHKey(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(fmt.Sprintf("fixture: generate ed25519 key: %v", err))
	}
	wire := append(sshString([]byte("ssh-ed25519")), sshString(pub)...)
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(wire) + " fx-fixture"
}

// sshString is the SSH "string" wire type: uint32 length + bytes.
func sshString(b []byte) []byte {
	return append([]byte{0, 0, 0, byte(len(b))}, b...)
}

var (
	fxMemberOnce sync.Once
	fxMemberName string
)

// fxSecondaryUser creates the one secondary user every set references as
// member / collaborator / follow target (root cannot be its own collaborator).
func fxSecondaryUser(t *testing.T) string {
	t.Helper()
	fxMemberOnce.Do(func() {
		name := uniqueRepoName("fx-member")
		status, out := apiJSON(t, "POST", "/admin/users", map[string]any{
			"username": name, "email": name + "@example.com", "password": fxUserPassword, "must_change_password": false,
		})
		if status >= 300 {
			panic(fmt.Sprintf("fixture: create secondary user: status %d: %s", status, out))
		}
		fxMemberName = name
	})
	return fxMemberName
}

var (
	fxActorOnce sync.Once
	fxActor     int64
)

// TestFixtureSetHasNoDeadFields: a fixture field no generated case resolves is
// a seed nobody reads — fixture rot in the making. The generated file pins
// the referenced fields by name (compile-checked access, auditable key set).
// Hermetic (no instance).
func TestFixtureSetHasNoDeadFields(t *testing.T) {
	typ := reflect.TypeOf(fixtureSet{})
	for i := 0; i < typ.NumField(); i++ {
		name := typ.Field(i).Name
		if name != "done" {
			if _, ok := _fxFields[name]; !ok {
				t.Errorf("fixtureSet.%s is seeded but no generated case resolves it — dead fixture", name)
			}
		}
	}
	for name := range _fxFields {
		if _, ok := typ.FieldByName(name); !ok {
			t.Errorf("generated cases resolve fixtureSet.%s, which does not exist", name)
		}
	}
}
