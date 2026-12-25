package dashboard

import (
	"context"
	"path/filepath"
	"time"

	"github.com/charmbracelet/bubbles/filepicker"
	bubblekey "github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/edgegrid/edgegrid/internal/db"
	"github.com/edgegrid/edgegrid/internal/job/wire"
	"github.com/edgegrid/edgegrid/internal/tui/style"
)

// how often the Jobs tab reads the job list again, every 5s
const jobsRefreshInterval = 5 * time.Second

// how many recent jobs are listed, the last 20, sent and ran together
const jobsLimit = 20

// what the Jobs tab hears while a job it sent is on its way
//
//	{JobID: "92029911-…", Peer: "anurag-gupta-nitro"}                                       accepted
//	{JobID: "92029911-…", Peer: "…", Stage: "running python train.py", StageSeconds: 64}    still going
type JobProgress struct {
	JobID        string
	Peer         string
	Stage        string
	StageSeconds int
}

// how a job sent from the Jobs tab ended: the other node's answer and where its files were saved
type JobOutcome struct {
	JobID      string
	Peer       string
	Result     wire.ResultResponse
	ResultsDir string // e.g. /home/me/.edgegrid/primary/results/92029911-…
}

// sends a folder as a job and waits for its result, e.g. job.Runner.Send wrapped in main.go
// declared here so the dashboard doesn't depend on how jobs travel
type JobSendFunc func(ctx context.Context, dir string, run []string, env *wire.Env, progress func(JobProgress)) (JobOutcome, error)

// lists the newest jobs, sent and ran, e.g. db.Store.RecentJobs
type RecentJobsFunc func(limit int) ([]db.JobRecord, error)

// connects the Jobs tab to sending jobs and to the job database
type JobsFuncs struct {
	Send   JobSendFunc
	Recent RecentJobsFunc
}

// which part of the Jobs tab has the keyboard
type jobsMode int

const (
	jobsBrowsing   jobsMode = iota // moving through the list of jobs
	jobsEditing                    // typing in the form
	jobsPicking                    // the folder picker is open
	jobsConfirming                 // asking "send 6 files (52.4 MiB)?"
	jobsDetail                     // one job's details
)

// the form's fields, in the order ↑/↓ moves through them
const (
	fieldFolder = iota
	fieldPython
	fieldCommand
	fieldCount
)

// a job sent from this screen, from the send until its answer
type jobFlight struct {
	kind     string
	files    int
	bytes    int64
	progress JobProgress
	outcome  *JobOutcome // set when it ended with an answer
	err      error       // set when sending or waiting failed
	updates  chan tea.Msg
}

type jobProgressMsg JobProgress

type jobDoneMsg struct {
	outcome JobOutcome
	err     error
}

type jobsRefreshMsg struct{}

func jobsRefreshCmd() tea.Cmd {
	return tea.Tick(jobsRefreshInterval, func(time.Time) tea.Msg { return jobsRefreshMsg{} })
}

// the Jobs tab: a form to send a folder, what the last send is doing, and the recent jobs
type jobsModel struct {
	funcs   JobsFuncs
	dataDir string
	mode    jobsMode

	fields       [fieldCount]textinput.Model
	focus        int
	pythonEdited bool        // the user typed a version, so a new folder doesn't overwrite it
	scan         *folderScan // the last folder read, nil until one is
	scanning     string      // the path being read right now, "" when none
	formErr      string
	picker       filepicker.Model

	flight *jobFlight

	jobs     []db.JobRecord
	selected int
	listErr  error

	width, height int
}

func newJobsModel(dataDir string) jobsModel {
	m := jobsModel{dataDir: dataDir}
	placeholders := [fieldCount]string{"drop, paste or type a folder", "empty for none, e.g. 3.12", "e.g. python train.py --epochs 10"}
	for i := range m.fields {
		ti := textinput.New()
		ti.Prompt = ""
		ti.Placeholder = placeholders[i]
		ti.CharLimit = 1024
		ti.TextStyle = lipgloss.NewStyle().Foreground(style.Accent)
		m.fields[i] = ti
	}
	return m
}

func (m jobsModel) WithSize(w, h int) jobsModel {
	m.width, m.height = w, h
	for i := range m.fields {
		m.fields[i].Width = max(w-24, 20)
	}
	m.picker.SetHeight(max(h-8, 5))
	return m
}

func (m jobsModel) Init() tea.Cmd { return jobsRefreshCmd() }

func (m jobsModel) refresh() jobsModel {
	if m.funcs.Recent == nil {
		return m
	}
	jobs, err := m.funcs.Recent(jobsLimit)
	m.jobs, m.listErr = jobs, err
	m.selected = min(m.selected, max(len(m.jobs)-1, 0))
	return m
}

// whether the keyboard is typing text or in a picker, so Tab and q stay with the Jobs tab
func (m jobsModel) capturesTextInput() bool {
	return m.mode == jobsEditing || m.mode == jobsPicking || m.mode == jobsConfirming
}

func (m jobsModel) helpText() string {
	switch m.mode {
	case jobsEditing:
		return "↑/↓ field   enter send   ctrl+o browse   esc leave form"
	case jobsPicking:
		return "↑/↓ move   enter/→ open   ← up   s use this folder   esc cancel"
	case jobsConfirming:
		return "enter send   esc back"
	case jobsDetail:
		return "esc back"
	}
	return "n new job   ↑/↓ select   enter details   Tab tabs   q quit"
}

// the folder picker, folders only; esc cancels instead of going up a folder
func newFolderPicker(start string, height int) filepicker.Model {
	p := filepicker.New()
	p.DirAllowed, p.FileAllowed = true, false
	p.CurrentDirectory = start
	p.AutoHeight = false
	p.SetHeight(height)
	p.KeyMap.Back = bubblekey.NewBinding(bubblekey.WithKeys("h", "backspace", "left"))
	p.KeyMap.Select = bubblekey.NewBinding(bubblekey.WithDisabled())
	return p
}

// the folder the picker opens in: the typed folder if it exists, else home
func (m jobsModel) pickerStart() string {
	if s := m.scan; s != nil && s.err == nil && s.path == cleanFolderPath(m.fields[fieldFolder].Value()) {
		return s.path
	}
	if home, err := filepath.Abs(cleanFolderPath("~")); err == nil {
		return home
	}
	return "."
}
