package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
)

func (c *fileCall) offline(ctx context.Context, args []string, prepare, check, server bool) error {
	// Even --check-offline=false must never fall back to a normal refresh.
	if c.given("git") || c.given("at") || prepare == check ||
		c.given("for-offline") != prepare || c.given("check-offline") != check ||
		c.given("compare-server") != server || server && !check {
		return Usagef("Use --for-offline or --check-offline [--compare-server] without --git or --at.")
	}
	if check && (len(args) != 1 || !server && c.given("drive")) {
		return Usagef("Give --check-offline one local folder. Add --compare-server to use --drive.")
	}
	if prepare && (len(args) < 1 || len(args) > 2) {
		return Usagef("Give --for-offline a new local folder and optionally a drive path.")
	}
	folder, err := offlineFolder(args[0])
	if err != nil {
		return err
	}
	if check {
		return c.checkOffline(ctx, folder, server)
	}
	arg := ""
	if len(args) == 2 {
		arg = args[1]
	}
	d, part, err := c.openTarget(ctx, arg)
	if err != nil {
		return err
	}
	info, err := d.Info(ctx)
	if err != nil {
		return err
	}
	r, err := prepareOffline(ctx, d, info, folder, part)
	if err != nil {
		return err
	}
	return c.showOfflineExport(folder, r)
}

type offlineSummary struct {
	To      string `json:"to"`
	Receipt string `json:"receipt"`
	Drive   string `json:"drive"`
	Epoch   string `json:"epoch"`
	Part    string `json:"folder"`
	Seq     int64  `json:"seq"`
	Files   int    `json:"files"`
	Folders int    `json:"folders"`
	Bytes   int64  `json:"bytes"`
}

func summarizeOffline(folder string, r offlineReceipt) offlineSummary {
	s := offlineSummary{To: folder, Receipt: offlineSidecar(folder), Drive: r.Drive, Epoch: r.Epoch, Part: r.Part, Seq: r.Seq}
	for _, e := range r.Entries {
		if e.Kind == api.File {
			s.Files++
			s.Bytes += e.Size
		} else {
			s.Folders++
		}
	}
	return s
}

func (c *fileCall) showOfflineExport(folder string, r offlineReceipt) error {
	s := struct {
		offlineSummary
		Renamed []string `json:"renamed,omitempty"`
		Runs    []string `json:"may_run_on_their_own,omitempty"`
	}{offlineSummary: summarizeOffline(folder, r)}
	for _, e := range r.Entries {
		if e.Local == "." {
			continue
		}
		if strings.TrimPrefix(e.Path, r.Part+"/") != e.Local {
			s.Renamed = append(s.Renamed, e.Path+" is "+e.Local+" here")
		}
		if e.Kind == api.File && runsAlone(e.Local) {
			s.Runs = append(s.Runs, e.Local)
		}
	}
	if c.json {
		return c.printJSON(s)
	}
	out := c.buffered()
	fmt.Fprintf(out, "Verified %s (%s) and %d folders in %s at snapshot %d.\n", fileCount(s.Files), readable(s.Bytes), s.Folders, oneLine(folder), s.Seq)
	fmt.Fprintf(out, "Keep the receipt beside the folder: %s\n", oneLine(s.Receipt))
	listSome(out, "Under another name", s.Renamed)
	listSome(out, "Programs may run these on their own. Review before opening", s.Runs)
	fmt.Fprintln(out, "This copy does not sync. Run bonito export --check-offline with the folder to check it.")
	return out.Flush()
}

type offlineReport struct {
	offlineSummary
	ServerChecked bool           `json:"server_checked"`
	ServerSeq     *int64         `json:"server_seq,omitempty"`
	LocalCounts   map[string]int `json:"local_counts"`
	ServerCounts  map[string]int `json:"server_counts,omitempty"`
	Differences   int            `json:"differences"`
	Rows          []offlineRow   `json:"rows"`
}

func (row offlineRow) differs() bool {
	return row.LocalStatus != "" && row.LocalStatus != "matched" ||
		row.ServerStatus != "" && row.ServerStatus != "matched"
}

func (c *fileCall) checkOffline(ctx context.Context, folder string, server bool) error {
	r, err := readOffline(folder)
	if err != nil {
		return err
	}
	rows, err := compareOfflineLocal(ctx, folder, r)
	if err != nil {
		return err
	}
	report := offlineReport{offlineSummary: summarizeOffline(folder, r), LocalCounts: make(map[string]int), ServerChecked: server, Rows: rows}
	if server {
		if c.drive == "" {
			c.drive = r.Drive
		}
		d, err := c.open(ctx)
		if err != nil {
			return err
		}
		combined, seq, err := compareOfflineServer(ctx, d, r, rows)
		if err != nil {
			return err
		}
		report.Rows, report.ServerSeq = combined, &seq
		report.ServerCounts = make(map[string]int)
	}
	for _, row := range report.Rows {
		if row.LocalStatus != "" {
			report.LocalCounts[row.LocalStatus]++
		}
		if row.ServerStatus != "" {
			report.ServerCounts[row.ServerStatus]++
		}
		if row.differs() {
			report.Differences++
		}
	}
	if c.json {
		err = c.printJSON(report)
	} else {
		err = c.showOfflineCheck(report)
	}
	if err == nil && report.Differences > 0 {
		return Exit(ExitFailed, nil)
	}
	return err
}

func (c *fileCall) showOfflineCheck(s offlineReport) error {
	out := c.buffered()
	fmt.Fprintf(out, "Snapshot %d, %s and %d folders. ", s.Seq, fileCount(s.Files), s.Folders)
	if s.ServerChecked {
		fmt.Fprintf(out, "Compared with server snapshot %d.\n", *s.ServerSeq)
	} else {
		fmt.Fprintln(out, "Server not checked.")
	}
	l := s.LocalCounts
	fmt.Fprintf(out, "Local entries: %d matched, %d changed, %d missing, %d extra, %d unreadable.\n",
		l["matched"], l["changed"], l["missing"], l["extra"], l["unreadable"])
	if s.ServerChecked {
		d := s.ServerCounts
		fmt.Fprintf(out, "Server entries: %d matched, %d changed, %d moved, %d moved and changed, %d replaced, %d missing or hidden, %d extra.\n",
			d["matched"], d["changed"], d["moved"], d["moved_changed"], d["replaced"], d["missing"], d["extra"])
	}
	for _, row := range s.Rows {
		if !row.differs() {
			continue
		}
		if row.LocalStatus != "" {
			fmt.Fprintf(out, "  %s  local %s", oneLine(row.Local), row.LocalStatus)
		}
		if row.ID != "" {
			fmt.Fprintf(out, "  original %s [%s rev %d]", oneLine(row.Path), row.ID, row.Rev)
		}
		if row.ServerStatus != "" {
			fmt.Fprintf(out, "  server %s", row.ServerStatus)
			if row.CurrentID != "" {
				fmt.Fprintf(out, " %s [%s rev %d]", oneLine(row.CurrentPath), oneLine(row.CurrentID), row.CurrentRev)
			}
			if row.ReplacementID != "" {
				fmt.Fprintf(out, "  original path now occupied by %s", oneLine(row.ReplacementID))
			}
		}
		if row.Problem != "" {
			fmt.Fprintf(out, "  %s", oneLine(row.Problem))
		}
		fmt.Fprintln(out)
	}
	fmt.Fprintln(out, "Read-only check. Nothing was uploaded or deleted.")
	return out.Flush()
}
