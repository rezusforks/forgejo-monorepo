package cmd

import (
	"context"
	"fmt"
	"strconv"

	"github.com/spf13/cobra"
)

// newPrStatusCmd shows the CI status checks for a pull request's head commit.
// It resolves the PR's head SHA, then fetches the combined commit status.
func newPrStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status <INDEX>",
		Short: "Show CI status checks for a pull request",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			index, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("invalid PR number: %s", args[0])
			}
			c, owner, repo, err := resolveClient(cmd)
			if err != nil {
				return err
			}
			pr, _, err := c.Repo.RepoGetPullRequest(context.Background(), owner, repo, index)
			if err != nil {
				return err
			}
			sha := ""
			ref := ""
			if pr.Head != nil {
				sha = pr.Head.Sha
				ref = pr.Head.Sha
				if ref == "" {
					ref = pr.Head.Ref
				}
			}
			if ref == "" {
				return fmt.Errorf("could not determine head SHA for PR #%d", index)
			}
			cs, _, err := c.Repo.RepoGetCombinedStatusByRef(context.Background(), owner, repo, ref, 1, 50)
			if err != nil {
				return err
			}
			overall := commitStateStr(cs.State)
			fmt.Printf("#%d %s\n", pr.Number, pr.Title)
			if sha != "" {
				fmt.Printf("Head: %s\n", sha)
			}
			fmt.Printf("Overall: %s %s\n", statusSymbol(overall), overall)
			if len(cs.Statuses) == 0 {
				fmt.Println("no status checks reported")
				return nil
			}
			fmt.Println()
			for _, st := range cs.Statuses {
				state := commitStateStr(st.Status)
				fmt.Printf("  %s %-9s %s\n", statusSymbol(state), state, st.Context)
				if st.Description != "" {
					fmt.Printf("      %s\n", st.Description)
				}
				if st.TargetUrl != "" {
					fmt.Printf("      %s\n", st.TargetUrl)
				}
			}
			return nil
		},
	}
}
