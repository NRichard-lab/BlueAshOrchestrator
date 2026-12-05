package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

// Mirrors of the daemon's Memories DTOs (hand-kept, like the other CLI DTOs).

type memoryAttachment struct {
	ID           string `json:"id"`
	RelPath      string `json:"relPath"`
	Size         int64  `json:"size"`
	SHA256       string `json:"sha256"`
	VersionCount int    `json:"versionCount"`
}

type memoryDTO struct {
	ID              string             `json:"id"`
	ScopeKind       string             `json:"scopeKind"`
	ScopeID         string             `json:"scopeId"`
	Title           string             `json:"title"`
	Note            string             `json:"note"`
	OriginSessionID string             `json:"originSessionId"`
	UpdatedAt       string             `json:"updatedAt"`
	Attachments     []memoryAttachment `json:"attachments"`
}

type memoryEngineStatus struct {
	State       string         `json:"state"`
	Version     string         `json:"version"`
	Error       string         `json:"error"`
	RuntimeDir  string         `json:"runtimeDir"`
	Initialized bool           `json:"initialized"`
	Index       map[string]int `json:"index"`
}

type memoryStoreStatus struct {
	State           string   `json:"state"`
	HomePath        string   `json:"homePath"`
	StoreID         string   `json:"storeId"`
	Reason          string   `json:"reason"`
	DefaultHome     string   `json:"defaultHome"`
	PointerLocation string   `json:"pointerLocation"`
	ReadOnly        bool     `json:"readOnly"`
	Warnings        []string `json:"warnings"`
	Stats           *struct {
		Memories    int   `json:"memories"`
		InTrash     int   `json:"inTrash"`
		Attachments int   `json:"attachments"`
		Versions    int   `json:"versions"`
		Bytes       int64 `json:"bytes"`
	} `json:"stats"`
	Engine                 memoryEngineStatus `json:"engine"`
	LegacyArtifactSessions int                `json:"legacyArtifactSessions"`
}

type memorySearchHit struct {
	MemoryID     string `json:"memoryId"`
	AttachmentID string `json:"attachmentId"`
	Title        string `json:"title"`
	RelPath      string `json:"relPath"`
	Snippet      string `json:"snippet"`
}

func newMemoryCommand(ctx *commandContext) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "memory",
		Aliases: []string{"memories"},
		Short:   "Keep files as memories that outlive the session",
		Long: "Memories are files kept in your Memories folder, outside the app. They outlive\n" +
			"the session that made them, keep their version history, and are found by search.\n" +
			"Installing, updating or removing the app never deletes them.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}

	var title, note, into string
	add := &cobra.Command{
		Use:   "add <path>...",
		Short: "Copy files or folders into a memory",
		Long: "Copy files or folders into Memories. The files are copied: the originals stay\n" +
			"where they are, and later edits to them are not picked up unless you add them\n" +
			"again, which records a new version. Without --into a new memory is created.",
		Example: `  ao memory add report.html --title "Q3 report"
  ao memory add site/ notes.md --note "Landing page and the reasoning behind it"
  ao memory add report.html --into 0195c0de-...`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return ctx.memoryAdd(cmd.Context(), cmd.OutOrStdout(), args, title, note, into)
		},
	}
	add.Flags().StringVar(&title, "title", "", "title of the new memory (default: the first file's name)")
	add.Flags().StringVar(&note, "note", "", "a sentence on what this is and why it matters")
	add.Flags().StringVar(&into, "into", "", "id of an existing memory to add the files to")
	cmd.AddCommand(add)
	cmd.AddCommand(newMemoryKeepCommand(ctx, "keep"))

	var session string
	var trash bool
	ls := &cobra.Command{
		Use:   "ls",
		Short: "List memories",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			q := url.Values{}
			if session != "" {
				q.Set("sessionId", session)
			}
			if trash {
				q.Set("trash", "true")
			}
			var out struct {
				Memories []memoryDTO `json:"memories"`
			}
			if err := ctx.getJSON(cmd.Context(), "memories?"+q.Encode(), &out); err != nil {
				return err
			}
			if len(out.Memories) == 0 {
				_, err := fmt.Fprintln(cmd.OutOrStdout(), "No memories.")
				return err
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			_, _ = fmt.Fprintln(w, "ID\tTITLE\tFILES\tSCOPE\tUPDATED")
			for _, m := range out.Memories {
				_, _ = fmt.Fprintf(w, "%s\t%s\t%d\t%s:%s\t%s\n", m.ID, m.Title, len(m.Attachments), m.ScopeKind, m.ScopeID, m.UpdatedAt)
			}
			return w.Flush()
		},
	}
	ls.Flags().StringVar(&session, "session", "", "only memories made by this session")
	ls.Flags().BoolVar(&trash, "trash", false, "list the trash instead")
	cmd.AddCommand(ls)

	cmd.AddCommand(&cobra.Command{
		Use:   "show <id>",
		Short: "Show a memory and its files",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var m memoryDTO
			if err := ctx.getJSON(cmd.Context(), "memories/"+url.PathEscape(args[0]), &m); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(out, "%s\n  id: %s\n  scope: %s:%s\n", m.Title, m.ID, m.ScopeKind, m.ScopeID)
			if m.Note != "" {
				_, _ = fmt.Fprintf(out, "  note: %s\n", m.Note)
			}
			for _, a := range m.Attachments {
				_, _ = fmt.Fprintf(out, "  %s  (%d bytes, %d version(s), id %s)\n", a.RelPath, a.Size, a.VersionCount, a.ID)
			}
			return nil
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:   "search <words>...",
		Short: "Find memories by words and, when the search engine runs, by meaning",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var res struct {
				Keyword           []memorySearchHit `json:"keyword"`
				Semantic          []memorySearchHit `json:"semantic"`
				SemanticAvailable bool              `json:"semanticAvailable"`
				SemanticError     string            `json:"semanticError"`
			}
			if err := ctx.postJSON(cmd.Context(), "memories/search", map[string]any{"query": strings.Join(args, " ")}, &res); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			show := func(label string, hits []memorySearchHit) {
				_, _ = fmt.Fprintf(out, "%s:\n", label)
				if len(hits) == 0 {
					_, _ = fmt.Fprintln(out, "  (nothing)")
				}
				for _, h := range hits {
					_, _ = fmt.Fprintf(out, "  %s / %s  (memory %s)\n", h.Title, h.RelPath, h.MemoryID)
					if s := strings.TrimSpace(strings.ReplaceAll(h.Snippet, "\n", " ")); s != "" {
						_, _ = fmt.Fprintf(out, "      %s\n", s)
					}
				}
			}
			if res.SemanticAvailable {
				show("By meaning", res.Semantic)
			} else {
				_, _ = fmt.Fprintln(out, "Search by meaning is off (the search engine is not running); showing word matches only.")
			}
			if res.SemanticError != "" {
				_, _ = fmt.Fprintf(out, "Search by meaning failed: %s\n", res.SemanticError)
			}
			show("By words", res.Keyword)
			return nil
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:   "export <file.zip> [id...]",
		Short: "Write memories, with every version and a hash manifest, to a zip file",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dest, err := filepath.Abs(args[0])
			if err != nil {
				return usageError{err}
			}
			var res struct {
				Destination string `json:"destination"`
				Memories    int    `json:"memories"`
				Files       int    `json:"files"`
			}
			if err := ctx.postJSON(cmd.Context(), "memories/export", map[string]any{"destination": dest, "ids": args[1:]}, &res); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Exported %d memories (%d files) to %s\n", res.Memories, res.Files, res.Destination)
			return err
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:   "rm <id>",
		Short: "Move a memory to the trash",
		Long:  "Move a memory to the trash in your Memories folder. Nothing is destroyed: `ao memory restore` brings it back.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := ctx.doJSON(cmd.Context(), http.MethodDelete, "memories/"+url.PathEscape(args[0]), nil, nil); err != nil {
				return err
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "Moved %s to the trash. `ao memory restore %s` brings it back.\n", args[0], args[0])
			return err
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "restore <id>",
		Short: "Take a memory back out of the trash",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var m memoryDTO
			if err := ctx.postJSON(cmd.Context(), "memories/"+url.PathEscape(args[0])+"/restore", nil, &m); err != nil {
				return err
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "Restored %q with %d file(s).\n", m.Title, len(m.Attachments))
			return err
		},
	})

	var yes bool
	trashCmd := &cobra.Command{Use: "trash", Short: "Manage the trash", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() }}
	empty := &cobra.Command{
		Use:   "empty",
		Short: "Permanently remove every memory in the trash",
		Long:  "Permanently remove every memory in the trash, with its files and the versions nothing\nelse uses. This cannot be undone, so it needs --yes.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !yes {
				return usageError{errors.New("usage: emptying the trash cannot be undone; pass --yes to confirm")}
			}
			var res struct {
				Removed int `json:"removed"`
			}
			if err := ctx.postJSON(cmd.Context(), "memories/trash/empty", map[string]bool{"confirm": true}, &res); err != nil {
				return err
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "Permanently removed %d memories.\n", res.Removed)
			return err
		},
	}
	empty.Flags().BoolVar(&yes, "yes", false, "confirm that the memories in the trash are removed for good")
	trashCmd.AddCommand(empty)
	cmd.AddCommand(trashCmd, newMemoryStoreCommand(ctx), newMemoryEngineCommand(ctx))
	cmd.AddCommand(&cobra.Command{
		Use:   "import",
		Short: "Copy the artifacts of earlier sessions into Memories",
		Long: "Copy the artifacts an earlier version kept in the app data folder into Memories:\n" +
			"files, version history and share links. The originals are only read, never\n" +
			"changed or removed. Running it again copies only what is not there yet.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var report struct {
				Status               string `json:"status"`
				Sessions             int    `json:"sessions"`
				FilesImported        int    `json:"filesImported"`
				FilesAlreadyImported int    `json:"filesAlreadyImported"`
				VersionsImported     int    `json:"versionsImported"`
				ShareLinksImported   int    `json:"shareLinksImported"`
				BytesCopied          int64  `json:"bytesCopied"`
				ReportPath           string `json:"reportPath"`
				Failures             []struct {
					SessionID string `json:"sessionId"`
					Path      string `json:"path"`
					Error     string `json:"error"`
				} `json:"failures"`
			}
			if err := ctx.postJSON(cmd.Context(), "memories/import", nil, &report); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(out, "Import %s: %d session(s), %d file(s) copied, %d already there, %d version(s), %d share link(s), %d bytes.\n",
				report.Status, report.Sessions, report.FilesImported, report.FilesAlreadyImported, report.VersionsImported, report.ShareLinksImported, report.BytesCopied)
			for _, f := range report.Failures {
				_, _ = fmt.Fprintf(out, "  not imported: %s %s: %s\n", f.SessionID, f.Path, f.Error)
			}
			_, _ = fmt.Fprintf(out, "Report: %s\n", report.ReportPath)
			if report.Status != "complete" {
				return errors.New("the import did not complete; run it again after fixing the cause")
			}
			return nil
		},
	})
	return cmd
}

func (c *commandContext) memoryAdd(ctx context.Context, out io.Writer, paths []string, title, note, into string) error {
	abs := make([]string, 0, len(paths))
	for _, p := range paths {
		if strings.TrimSpace(p) == "" {
			return usageError{errors.New("usage: paths must be non-empty")}
		}
		full, err := filepath.Abs(p)
		if err != nil {
			return usageError{err}
		}
		if _, err := os.Stat(full); err != nil {
			return usageError{fmt.Errorf("usage: %s: %w", p, err)}
		}
		abs = append(abs, full)
	}
	var m memoryDTO
	if into != "" {
		if title != "" || note != "" {
			return usageError{errors.New("usage: --title and --note describe a new memory and cannot be used with --into")}
		}
		if err := c.postJSON(ctx, "memories/"+url.PathEscape(into)+"/files", map[string]any{"paths": abs, "source": "agent", "harness": os.Getenv("AO_HARNESS")}, &m); err != nil {
			return err
		}
	} else {
		sessionID := strings.TrimSpace(os.Getenv("AO_SESSION_ID"))
		body := map[string]any{"title": title, "note": note, "paths": abs, "sessionId": sessionID, "harness": os.Getenv("AO_HARNESS")}
		if sessionID != "" {
			body["origin"] = "agent"
		} else {
			body["origin"] = "user"
		}
		// A memory belongs to the project it was made in; outside one it is the user's own.
		if project := strings.TrimSpace(os.Getenv("AO_PROJECT_ID")); project != "" {
			body["scopeKind"], body["scopeId"] = "project", project
		} else {
			body["scopeKind"], body["scopeId"] = "user", "me"
		}
		if err := c.postJSON(ctx, "memories", body, &m); err != nil {
			return err
		}
	}
	names := make([]string, 0, len(m.Attachments))
	for _, a := range m.Attachments {
		names = append(names, a.RelPath)
	}
	shown := names
	if len(shown) > 8 {
		shown = append(append([]string{}, names[:8]...), fmt.Sprintf("and %d more", len(names)-8))
	}
	_, err := fmt.Fprintf(out, "Saved memory %q (%s) with %d file(s): %s.\nThese are copies. To update one later, add the file again with --into %s.\n",
		m.Title, m.ID, len(names), strings.Join(shown, ", "), m.ID)
	return err
}

func printMemoryStore(out io.Writer, s memoryStoreStatus) {
	_, _ = fmt.Fprintf(out, "State: %s\n", s.State)
	if s.HomePath != "" {
		_, _ = fmt.Fprintf(out, "Folder: %s\n", s.HomePath)
	}
	if s.StoreID != "" {
		_, _ = fmt.Fprintf(out, "Store id: %s\n", s.StoreID)
	}
	if s.Reason != "" {
		_, _ = fmt.Fprintf(out, "Why: %s\n", s.Reason)
	}
	if s.State == "unconfigured" {
		_, _ = fmt.Fprintf(out, "Suggested folder: %s\nCreate it with: ao memory store create \"%s\"\n", s.DefaultHome, s.DefaultHome)
	}
	if s.ReadOnly {
		_, _ = fmt.Fprintln(out, "Read-only: another process has the store open, or it was written by a newer version.")
	}
	for _, w := range s.Warnings {
		_, _ = fmt.Fprintf(out, "Warning: %s\n", w)
	}
	if s.Stats != nil {
		_, _ = fmt.Fprintf(out, "Holds: %d memories, %d files, %d versions, %d bytes; %d in the trash\n", s.Stats.Memories, s.Stats.Attachments, s.Stats.Versions, s.Stats.Bytes, s.Stats.InTrash)
	}
	_, _ = fmt.Fprintf(out, "Location recorded in: %s\n", s.PointerLocation)
	_, _ = fmt.Fprintf(out, "Search engine: %s (Hindsight %s)\n", s.Engine.State, s.Engine.Version)
	if s.Engine.Error != "" {
		_, _ = fmt.Fprintf(out, "Search engine error: %s\n", s.Engine.Error)
	}
	if s.LegacyArtifactSessions > 0 {
		_, _ = fmt.Fprintf(out, "Earlier artifacts: %d session folder(s) can be copied in with `ao memory import`.\n", s.LegacyArtifactSessions)
	}
}

func newMemoryStoreCommand(ctx *commandContext) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "store",
		Short: "Show or choose where memories are kept",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "status",
		Short: "Show the Memories folder and whether it can be used",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var s memoryStoreStatus
			if err := ctx.getJSON(cmd.Context(), "memories/store", &s); err != nil {
				return err
			}
			printMemoryStore(cmd.OutOrStdout(), s)
			return nil
		},
	})
	action := func(use, short, long, route string) *cobra.Command {
		return &cobra.Command{
			Use: use + " <folder>", Short: short, Long: long, Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				folder, err := filepath.Abs(args[0])
				if err != nil {
					return usageError{err}
				}
				var s memoryStoreStatus
				if err := ctx.postJSON(cmd.Context(), "memories/store/"+route, map[string]string{"path": folder}, &s); err != nil {
					return err
				}
				printMemoryStore(cmd.OutOrStdout(), s)
				return nil
			},
		}
	}
	cmd.AddCommand(
		action("create", "Create a new, empty Memories store in a folder",
			"Create a new, empty Memories store. The folder must be new or empty, and outside the\ninstall folder and the app data folder. This is the only command that creates a store.", "create"),
		action("locate", "Use an existing Memories store in a folder",
			"Point the app at a folder that already holds a Memories store, for example after\nreinstalling, on a new Windows profile, or after copying the folder from another machine.", "locate"),
		action("move", "Copy the store to another folder, verify the copy, and switch to it",
			"Copy the whole store to a new folder, re-read every copied file to check its hash, and\nonly then switch to the copy. The old folder is left as it is for you to delete.", "move"),
	)
	return cmd
}

func newMemoryEngineCommand(ctx *commandContext) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "engine",
		Short: "Manage the search engine that finds memories by meaning",
		Long: "Search by meaning is done by Hindsight, run locally beside your Memories folder.\n" +
			"It is optional: memories, their versions and word search work without it. Its\n" +
			"index is built from your files and can be rebuilt at any time.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	show := func(out io.Writer, e memoryEngineStatus) {
		_, _ = fmt.Fprintf(out, "Search engine: %s (Hindsight %s)\nRuntime folder: %s\n", e.State, e.Version, e.RuntimeDir)
		if e.Error != "" {
			_, _ = fmt.Fprintf(out, "Error: %s\n", e.Error)
		}
		for state, n := range e.Index {
			_, _ = fmt.Fprintf(out, "  %s: %d file(s)\n", state, n)
		}
	}
	cmd.AddCommand(&cobra.Command{
		Use: "status", Short: "Show whether the search engine is installed and running", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var s memoryStoreStatus
			if err := ctx.getJSON(cmd.Context(), "memories/store", &s); err != nil {
				return err
			}
			show(cmd.OutOrStdout(), s.Engine)
			return nil
		},
	})
	for _, a := range []struct{ use, short, long string }{
		{"setup", "Download and install the search engine, then start it",
			"Install the search engine's runtime (about 2 GB with its models, downloaded from the\nPython package index and Hugging Face) into its own folder, then start it. Needs Python 3.11\nor newer. The runtime holds none of your data and can be deleted and set up again."},
		{"start", "Start the search engine", ""},
		{"stop", "Stop the search engine", ""},
		{"rebuild", "Discard the search index and build it again from your files", "Discard the search index and build it again from the files in your Memories folder.\nYour files and their versions are not touched."},
	} {
		cmd.AddCommand(&cobra.Command{
			Use: a.use, Short: a.short, Long: a.long, Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				var e memoryEngineStatus
				if err := ctx.postJSON(cmd.Context(), "memories/engine/"+cmd.Name(), nil, &e); err != nil {
					return err
				}
				show(cmd.OutOrStdout(), e)
				if cmd.Name() == "setup" || cmd.Name() == "rebuild" {
					_, _ = fmt.Fprintln(cmd.OutOrStdout(), "This continues in the background. Check progress with `ao memory engine status`.")
				}
				return nil
			},
		})
	}
	return cmd
}
