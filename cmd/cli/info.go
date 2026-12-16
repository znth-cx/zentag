package main

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"github.com/znth-cx/zentag/core/naming"
	"github.com/znth-cx/zentag/core/sources/files"
)

var infoCmd = &cobra.Command{
	Use:   "info <path>",
	Short: "Print the torrent title and MediaInfo block for the upload page",
	Long: `info prints what the upload page asks for (RULES §7): the torrent title, which is the item's directory name, and the
MediaInfo text of the item's first audio file. When the tags give a different RULES §3 name, it says so.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		path := args[0]
		layout, err := files.Discover(path, nil)
		if err != nil {
			return fmt.Errorf("info: %w", err)
		}
		fw := newFFmpegWrapper(cfg.FFmpegPath, cfg.FFprobePath)
		mi := newMediaInfoWrapper(cfg.MediaInfoPath)

		title := filepath.Base(layout.Root)
		var expected string
		if meta, err := files.Gather(ctx, fw, mi, path, nil); err == nil {
			meta.OriginalPath = layout.Root
			if name, err := naming.DirectoryName(ctx, namingMeta(meta)); err == nil {
				expected = name
			}
		} else {
			checkLogger().DebugContext(ctx, "info: gather failed, no expected name", "path", path, "error", err)
		}
		if layout.SingleFile && expected != "" && title != expected {
			// a bare file: the upload directory does not exist yet, so its RULES name is the title
			title = expected
		}

		dump, err := mi.Dump(ctx, layout.Files[0].Path)
		if err != nil {
			return fmt.Errorf("info: %w", err)
		}
		dump = redactCompleteName(dump)

		out := cmd.OutOrStdout()
		fmt.Fprintf(out, "Torrent title:\n%s\n", title)
		if expected != "" && expected != title {
			fmt.Fprintf(out, "\n%s\n", checkWarnStyle.Render(fmt.Sprintf("Note: the tags give the RULES §3 name %q; zentag check explains the difference.", expected)))
		}
		fmt.Fprintf(out, "\nMediaInfo (%s):\n%s\n", filepath.Base(layout.Files[0].Path), strings.TrimRight(dump, "\r\n"))
		return nil
	},
}

func init() {
	rootCmd.AddCommand(infoCmd)
}

// redactCompleteName keeps only the file name in MediaInfo's "Complete name" line, so the text pasted on the upload page (RULES §7)
// does not leak the local directory layout or user name.
func redactCompleteName(dump string) string {
	lines := strings.Split(dump, "\n")
	for i, l := range lines {
		if !strings.HasPrefix(l, "Complete name") {
			continue
		}
		if j := strings.Index(l, ": "); j >= 0 {
			v := strings.TrimRight(l[j+2:], "\r")
			base := v[strings.LastIndexAny(v, `/\`)+1:]
			lines[i] = l[:j+2] + base + l[j+2+len(v):]
		}
	}
	return strings.Join(lines, "\n")
}
