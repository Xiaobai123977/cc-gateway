package worktree

import "slices"

type Repo struct {
	Root       string `json:"repo_root"`
	BaseBranch string `json:"base_branch"`
}

type Workspace struct {
	Repo
	ID          string   `json:"task_id"`
	Path        string   `json:"worktree_path"`
	Branch      string   `json:"branch"`
	BaseCommit  string   `json:"base_commit"`
	RunDir      string   `json:"run_dir"`
	LinkedPaths []string `json:"symlink_paths,omitempty"`
}

type Change struct {
	Path    string `json:"path"`
	Added   int    `json:"added"`
	Deleted int    `json:"deleted"`
	Binary  bool   `json:"binary,omitempty"`
}

type Diff struct {
	Files      []Change     `json:"files"`
	Added      int          `json:"added"`
	Deleted    int          `json:"deleted"`
	TreeHash   string       `json:"-"`
	BaseHead   string       `json:"-"`
	Ancestor   string       `json:"-"`
	PathErrors []string     `json:"-"`
	Conflict   *MergeResult `json:"-"`
}

type MergeResult struct {
	Status           string       `json:"status"`
	Commit           string       `json:"merge_commit,omitempty"`
	ConflictingFiles []string     `json:"conflicting_files,omitempty"`
	ConflictSummary  string       `json:"conflict_summary,omitempty"`
	Files            []MergedFile `json:"-"`
	FilesTotal       int          `json:"-"`
}

func (r *MergeResult) Clone() *MergeResult {
	if r == nil {
		return nil
	}
	out := *r
	out.ConflictingFiles = slices.Clone(r.ConflictingFiles)
	out.Files = slices.Clone(r.Files)
	return &out
}

type MergedFile struct {
	Path    string `json:"path"`
	Status  string `json:"status,omitempty"`
	Added   int    `json:"added"`
	Deleted int    `json:"deleted"`
}

type MergedTree struct {
	Dir, Hash string
	Commit    string
}
