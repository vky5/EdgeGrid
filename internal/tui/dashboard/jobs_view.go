package dashboard

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/tui/style"
)

// how many of a finished job's last output lines are shown
const outputTailLines = 8

// the Jobs tab
//
//	New job
//	Folder    ~/mnist-job
//	          6 files, 52.4 MiB · requirements.txt found
//	Python    3.12
//	Command   python train.py --epochs 10
//
//	job 92029911 → anurag-gupta-nitro
//	running python train.py --epochs 10 (1m so far)
//
//	Recent jobs
//	› 19:25  sent  mnist-job  anurag-gupta-nitro  done     1m28s  2 files
//	  18:46  ran   mnist-job  anurag-gupta-nitro  done        26s  2 files
func (m jobsModel) View() string {
	if m.funcs.Send == nil && m.funcs.Recent == nil {
		return lipgloss.NewStyle().Foreground(style.Muted).Render("jobs are not available on this node")
	}
	switch m.mode {
	case jobsPicking:
		return style.Title.Render("Pick the job's folder") + "\n" +
			lipgloss.NewStyle().Foreground(style.Muted).Render(m.picker.CurrentDirectory) + "\n\n" + m.picker.View()
	case jobsDetail:
		if m.selected < len(m.jobs) {
			return m.detailView(m.jobs[m.selected])
		}
	}
	parts := []string{m.formView()}
	if f := m.flightView(); f != "" {
		parts = append(parts, f)
	}
	parts = append(parts, m.listView())
	return strings.Join(parts, "\n\n")
}

func (m jobsModel) formView() string {
	muted := lipgloss.NewStyle().Foreground(style.Muted)
	label := func(i int, name string) string {
		s := fmt.Sprintf("%-9s ", name)
		if m.mode == jobsEditing && m.focus == i {
			return style.Selected.Render(s)
		}
		return s
	}
	lines := []string{style.Title.Render("New job")}
	if m.mode == jobsBrowsing || m.mode == jobsDetail {
		lines = append(lines, muted.Render("press n to fill in a folder, a Python version and a command"))
	}
	lines = append(lines, label(fieldFolder, "Folder")+m.fields[fieldFolder].View())
	lines = append(lines, "          "+m.folderNote())
	lines = append(lines, label(fieldPython, "Python")+m.fields[fieldPython].View())
	lines = append(lines, label(fieldCommand, "Command")+m.fields[fieldCommand].View())

	switch {
	case m.mode == jobsConfirming:
		env, _ := envFor(m.fields[fieldPython].Value())
		lines = append(lines, "", style.Selected.Render(fmt.Sprintf("send %d files (%s), %s, to an online peer?  enter yes · esc back",
			m.scan.files, humanBytes(m.scan.bytes), envLabel(env))))
	case m.formErr != "":
		lines = append(lines, "", style.ErrorText.Render(m.formErr))
	}
	return strings.Join(lines, "\n")
}

// the line under the folder: its size and what was found, or why it can't be sent
func (m jobsModel) folderNote() string {
	muted := lipgloss.NewStyle().Foreground(style.Muted)
	path := cleanFolderPath(m.fields[fieldFolder].Value())
	switch {
	case path == "":
		return muted.Render("ctrl+o to browse")
	case m.scanning == path:
		return muted.Render("counting…")
	case m.scan == nil || m.scan.path != path:
		return muted.Render("move to the next field to count its files")
	case m.scan.err != nil:
		return style.ErrorText.Render(m.scan.err.Error())
	}
	note := fmt.Sprintf("%d files, %s", m.scan.files, humanBytes(m.scan.bytes))
	if m.scan.hasReqs {
		note += " · requirements.txt found"
	} else {
		note += " · no requirements.txt at the top of this folder"
	}
	if m.scan.hasReqs && strings.TrimSpace(m.fields[fieldPython].Value()) == "" {
		return muted.Render(note) + style.ErrorText.Render(" · no Python version, so it won't be installed")
	}
	return muted.Render(note)
}

// what the last job sent from here is doing, or how it ended; "" if none was sent
func (m jobsModel) flightView() string {
	f := m.flight
	if f == nil {
		return ""
	}
	muted := lipgloss.NewStyle().Foreground(style.Muted)
	head := fmt.Sprintf("%s: %d files, %s", f.kind, f.files, humanBytes(f.bytes))
	if p := f.progress; p.Peer != "" {
		head = fmt.Sprintf("job %s → %s", shortID(p.JobID), p.Peer)
	}
	lines := []string{style.Title.Render(head)}

	switch {
	case f.err != nil:
		lines = append(lines, style.ErrorText.Render(f.err.Error()))
	case f.outcome != nil:
		if err := f.outcome.Result.Err(); err != nil {
			lines = append(lines, style.ErrorText.Render(err.Error()))
			break
		}
		lines = append(lines, lastLines(string(f.outcome.Result.Output), outputTailLines)...)
		if n := len(f.outcome.Result.Files); n > 0 {
			lines = append(lines, lipgloss.NewStyle().Foreground(greenColor).Render(fmt.Sprintf("saved %d files to %s", n, f.outcome.ResultsDir)))
		}
	case f.progress.Stage != "":
		stage := f.progress.Stage
		if f.progress.StageSeconds >= 60 {
			stage += fmt.Sprintf(" (%s so far)", roughSeconds(f.progress.StageSeconds))
		}
		lines = append(lines, lipgloss.NewStyle().Foreground(style.Accent).Render(stage))
	case f.progress.Peer != "":
		lines = append(lines, muted.Render("accepted, waiting for the first answer…"))
	default:
		lines = append(lines, muted.Render("sending to an online peer…"))
	}
	return strings.Join(lines, "\n")
}

func (m jobsModel) listView() string {
	muted := lipgloss.NewStyle().Foreground(style.Muted)
	lines := []string{style.Title.Render("Recent jobs")}
	switch {
	case m.listErr != nil:
		return strings.Join(append(lines, style.ErrorText.Render("jobs: "+m.listErr.Error())), "\n")
	case len(m.jobs) == 0:
		return strings.Join(append(lines, muted.Render("no jobs yet")), "\n")
	}
	for i, j := range m.jobs {
		row := fmt.Sprintf("%s  %-4s  %-14s  %-20s  %s  %6s  %s",
			j.StartedAt.Local().Format("Jan 02 15:04"), roleWord(j.Role), truncate(j.Kind, 14), truncate(j.PeerHostname, 20),
			statusCell(j.Status), jobDuration(j), filesWord(len(j.Files)))
		if i == m.selected && m.mode == jobsBrowsing {
			row = style.Selected.Render("› ") + row
		} else {
			row = "  " + row
		}
		lines = append(lines, row)
	}
	return strings.Join(lines, "\n")
}

// one job in full: who, when, how it ended, its files and its last output
func (m jobsModel) detailView(j db.JobRecord) string {
	muted := lipgloss.NewStyle().Foreground(style.Muted)
	who := "sent to"
	if j.Role == db.RoleReceived {
		who = "ran for"
	}
	lines := []string{
		style.Title.Render(fmt.Sprintf("%s  %s", j.Kind, j.JobID)),
		fmt.Sprintf("%-9s %s %s", "Peer", who, j.PeerHostname),
		fmt.Sprintf("%-9s %s", "Started", j.StartedAt.Local().Format("Jan 02 15:04:05")),
		fmt.Sprintf("%-9s %s  %s", "Status", statusCell(j.Status), jobDuration(j)),
	}
	if j.Error != "" {
		lines = append(lines, style.ErrorText.Render(j.Error))
	}
	if len(j.Files) > 0 {
		lines = append(lines, "", fmt.Sprintf("Files in %s", filepath.Join(m.dataDir, "results", j.JobID)))
		for _, f := range j.Files {
			lines = append(lines, fmt.Sprintf("  %-30s %10s", truncate(f.Name, 30), humanBytes(f.Size)))
		}
	}
	if out := lastLines(string(j.Output), outputTailLines); len(out) > 0 {
		lines = append(lines, "", "Last output")
		lines = append(lines, out...)
	}
	if j.Status == db.JobRunning && j.Role == db.RoleSent {
		lines = append(lines, "", muted.Render("still running; the dashboard checks on it now and then"))
	}
	return strings.Join(lines, "\n")
}

// the last n non-empty lines of a job's output
func lastLines(out string, n int) []string {
	var lines []string
	for _, l := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	return lines[max(len(lines)-n, 0):]
}

func roleWord(r db.Role) string {
	if r == db.RoleReceived {
		return "ran"
	}
	return "sent"
}

// the status, coloured and padded so the columns after it line up
func statusCell(s db.JobStatus) string {
	text := fmt.Sprintf("%-7s", s)
	switch s {
	case db.JobDone:
		return lipgloss.NewStyle().Foreground(greenColor).Render(text)
	case db.JobRunning:
		return lipgloss.NewStyle().Foreground(style.Accent).Render(text)
	}
	return lipgloss.NewStyle().Foreground(style.Danger).Render(text)
}

// how long a job took, or has taken so far, e.g. "26s", "1m28s", "2h05m"
func jobDuration(j db.JobRecord) string {
	end := j.FinishedAt
	if end.IsZero() {
		end = time.Now()
	}
	d := end.Sub(j.StartedAt).Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
}

// a stage's seconds cut to minutes, e.g. 64 → "1m", 4380 → "1h13m"
func roughSeconds(s int) string {
	if s < 3600 {
		return fmt.Sprintf("%dm", s/60)
	}
	return fmt.Sprintf("%dh%dm", s/3600, s%3600/60)
}

func filesWord(n int) string {
	switch n {
	case 0:
		return ""
	case 1:
		return "1 file"
	}
	return fmt.Sprintf("%d files", n)
}

// the first part of a job ID, enough to tell jobs apart, e.g. 92029911
func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
