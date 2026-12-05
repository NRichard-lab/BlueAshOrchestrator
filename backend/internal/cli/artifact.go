package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

// maxListedRootFiles bounds how many unregistered root files one
// ao memory keep names; the rest are counted.
const maxListedRootFiles = 5

type artifactRegisterRequest struct {
	Paths []string `json:"paths"`
}

type artifactRegisterResponse struct {
	Registered     []string `json:"registered"`
	OtherFiles     int      `json:"otherFiles"`
	OtherRootFiles []string `json:"otherRootFiles"`
}

func newArtifactCommand(ctx *commandContext) *cobra.Command {
	cmd := &cobra.Command{
		Use:        "artifact",
		Short:      "Renamed: use ao memory keep",
		Hidden:     true,
		Args:       cobra.NoArgs,
		RunE:       func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(newMemoryKeepCommand(ctx, "add"))
	return cmd
}

// newMemoryKeepCommand is `ao memory keep`: it marks files in the session's
// folder as the session's deliverables. The folder is the session's memory, so
// a kept file outlives the session. use is "keep", or "add" for the old
// `ao artifact add` spelling.
func newMemoryKeepCommand(ctx *commandContext, use string) *cobra.Command {
	return &cobra.Command{
		Use:   use + " <path>...",
		Short: "Mark files in this session's memory folder as its deliverables",
		Long: "Mark files or bundle directories in this session's memory folder as its\n" +
			"deliverables. Only kept files are listed as the session's memories. Other files\n" +
			"stay in the folder, so links between them keep working. The folder is in the\n" +
			"user's Memories store, so what is in it outlives the session.\n\n" +
			"A path is absolute, or relative to the session's memory folder. Run this once per\n" +
			"path, not after every edit. A file renamed or moved inside the folder stays\n" +
			"kept; a copy is a new file. To keep a file from anywhere else, use ao memory add.",
		Example: `  ao memory keep report.html
  ao memory keep brand.html icons/app.icon`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return ctx.artifactAdd(cmd.Context(), cmd.OutOrStdout(), args)
		},
	}
}

func (c *commandContext) artifactAdd(ctx context.Context, out io.Writer, paths []string) error {
	sessionID := strings.TrimSpace(os.Getenv("AO_SESSION_ID"))
	if sessionID == "" {
		return usageError{errors.New("usage: AO_SESSION_ID is required")}
	}
	for _, path := range paths {
		if strings.TrimSpace(path) == "" {
			return usageError{errors.New("usage: paths must be non-empty")}
		}
	}
	var response artifactRegisterResponse
	path := "sessions/" + url.PathEscape(sessionID) + "/artifact-registrations"
	if err := c.postJSON(ctx, path, artifactRegisterRequest{Paths: paths}, &response); err != nil {
		return err
	}
	_, err := io.WriteString(out, artifactAddSummary(response))
	return err
}

// artifactAddSummary tells the agent what the user will and won't see. Files
// left unregistered do not appear as artifacts, and nothing else says so.
func artifactAddSummary(r artifactRegisterResponse) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Kept %s.\n", strings.Join(r.Registered, ", "))
	if r.OtherFiles > 0 {
		noun := "files stay"
		if r.OtherFiles == 1 {
			noun = "file stays"
		}
		fmt.Fprintf(&b, "%d other %s in the folder but won't be listed as this session's memories.\n", r.OtherFiles, noun)
	}
	if len(r.OtherRootFiles) > 0 {
		shown := r.OtherRootFiles[:min(len(r.OtherRootFiles), maxListedRootFiles)]
		names := strings.Join(shown, ", ")
		if extra := len(r.OtherRootFiles) - len(shown); extra > 0 {
			names = fmt.Sprintf("%s and %d more", names, extra)
		}
		fmt.Fprintf(&b, "Not listed at the folder root: %s. Run ao memory keep on any that are deliverables.\n", names)
	}
	return b.String()
}
