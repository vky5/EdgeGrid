package dashboard

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/edgegrid/edgegrid/internal/job/wire"
)

func (m jobsModel) Update(msg tea.Msg) (jobsModel, tea.Cmd) {
	switch msg := msg.(type) {
	case jobsRefreshMsg:
		return m.refresh(), jobsRefreshCmd()
	case folderScannedMsg:
		return m.scanned(folderScan(msg)), nil
	case jobProgressMsg:
		if m.flight != nil {
			m.flight.progress = JobProgress(msg)
			return m, waitJobCmd(m.flight.updates)
		}
		return m, nil
	case jobDoneMsg:
		if m.flight != nil {
			if msg.err != nil {
				m.flight.err = msg.err
			} else {
				m.flight.outcome = &msg.outcome
			}
		}
		return m.refresh(), nil
	case tea.KeyMsg:
		switch m.mode {
		case jobsEditing:
			return m.updateEditing(msg)
		case jobsPicking:
			return m.updatePicking(msg)
		case jobsConfirming:
			return m.updateConfirming(msg)
		case jobsDetail:
			if msg.Type == tea.KeyEsc {
				m.mode = jobsBrowsing
			}
			return m, nil
		}
		return m.updateBrowsing(msg)
	}
	// anything else, e.g. the picker reading a folder
	if m.mode == jobsPicking {
		var cmd tea.Cmd
		m.picker, cmd = m.picker.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m jobsModel) updateBrowsing(key tea.KeyMsg) (jobsModel, tea.Cmd) {
	switch key.String() {
	case "n":
		m.mode = jobsEditing
		return m, m.focusField(m.focus)
	case "up", "k":
		m.selected = max(m.selected-1, 0)
	case "down", "j":
		m.selected = min(m.selected+1, max(len(m.jobs)-1, 0))
	case "enter":
		if len(m.jobs) > 0 {
			m.mode = jobsDetail
		}
	}
	return m, nil
}

func (m jobsModel) updateEditing(key tea.KeyMsg) (jobsModel, tea.Cmd) {
	switch key.String() {
	case "esc":
		m.fields[m.focus].Blur()
		m.mode = jobsBrowsing
		return m, m.maybeScan()
	case "up", "shift+tab":
		return m, tea.Batch(m.maybeScan(), m.focusField((m.focus+fieldCount-1)%fieldCount))
	case "down", "tab":
		return m, tea.Batch(m.maybeScan(), m.focusField((m.focus+1)%fieldCount))
	case "ctrl+o":
		m.fields[m.focus].Blur()
		m.picker = newFolderPicker(m.pickerStart(), max(m.height-8, 5))
		m.mode = jobsPicking
		return m, m.picker.Init()
	case "ctrl+u":
		m.fields[m.focus].SetValue("") // a second dropped folder is glued onto the first, so this clears it
		return m, nil
	case "enter":
		cmd := m.maybeScan()
		if m.formErr = m.checkForm(); m.formErr == "" {
			m.fields[m.focus].Blur()
			m.mode = jobsConfirming
		}
		return m, cmd
	}
	before := m.fields[m.focus].Value()
	var cmd tea.Cmd
	m.fields[m.focus], cmd = m.fields[m.focus].Update(key)
	if m.focus == fieldPython && m.fields[fieldPython].Value() != before {
		m.pythonEdited = true
	}
	m.formErr = ""
	return m, cmd
}

func (m jobsModel) updatePicking(key tea.KeyMsg) (jobsModel, tea.Cmd) {
	switch key.String() {
	case "esc":
		m.mode = jobsEditing
		return m, m.focusField(fieldFolder)
	case "s":
		m.fields[fieldFolder].SetValue(m.picker.CurrentDirectory)
		m.mode = jobsEditing
		return m, tea.Batch(m.focusField(fieldFolder), m.maybeScan())
	}
	var cmd tea.Cmd
	m.picker, cmd = m.picker.Update(key)
	return m, cmd
}

func (m jobsModel) updateConfirming(key tea.KeyMsg) (jobsModel, tea.Cmd) {
	switch key.String() {
	case "esc":
		m.mode = jobsEditing
		return m, m.focusField(m.focus)
	case "enter":
		return m.startSend()
	}
	return m, nil
}

// moves the cursor to field i
func (m *jobsModel) focusField(i int) tea.Cmd {
	m.fields[m.focus].Blur()
	m.focus = i
	m.fields[i].Focus()
	return textinput.Blink
}

// starts reading the typed folder if it isn't the one already read or being read
func (m *jobsModel) maybeScan() tea.Cmd {
	path := cleanFolderPath(m.fields[fieldFolder].Value())
	if path == "" || path == m.scanning || (m.scan != nil && m.scan.path == path) {
		return nil
	}
	m.scanning = path
	return scanFolderCmd(path)
}

// keeps a finished folder count, unless the folder was changed again since
func (m jobsModel) scanned(s folderScan) jobsModel {
	if s.path != m.scanning {
		return m
	}
	m.scanning = ""
	m.scan = &s
	if s.err == nil && !m.pythonEdited {
		m.fields[fieldPython].SetValue(s.pythonVersion)
	}
	return m
}

// what stops the form from being sent, or "" when it can be
//
//	folder not read yet           → "counting the folder's files…"
//	folder is a file              → "drop the folder, not train.py"
//	version "3"                   → `python env: "3" is not a version like 3.12 or 3.12.8`
//	command with a pipe           → "no shell on the other node: …"
//	a job from here still running → "the last job is still running; wait for it to end"
func (m jobsModel) checkForm() string {
	switch {
	case m.flight != nil && m.flight.outcome == nil && m.flight.err == nil:
		return "the last job is still running; wait for it to end"
	case m.funcs.Send == nil:
		return "sending jobs is not available on this node"
	}
	path := cleanFolderPath(m.fields[fieldFolder].Value())
	switch {
	case path == "":
		return "drop, paste or type the job's folder"
	case m.scan == nil || m.scan.path != path:
		return "counting the folder's files… press enter again in a moment"
	case m.scan.err != nil:
		return m.scan.err.Error()
	case m.scan.files == 0:
		return "the folder has no files to send"
	}
	if _, err := envFor(m.fields[fieldPython].Value()); err != nil {
		return err.Error()
	}
	if _, err := splitCommand(m.fields[fieldCommand].Value()); err != nil {
		return err.Error()
	}
	return ""
}

// sends the form's job in the background; its progress and answer come back as messages
func (m jobsModel) startSend() (jobsModel, tea.Cmd) {
	if m.formErr = m.checkForm(); m.formErr != "" {
		m.mode = jobsEditing
		return m, m.focusField(m.focus)
	}
	env, _ := envFor(m.fields[fieldPython].Value())
	run, _ := splitCommand(m.fields[fieldCommand].Value())
	dir := m.scan.path

	updates := make(chan tea.Msg, 8)
	m.flight = &jobFlight{kind: filepath.Base(dir), files: m.scan.files, bytes: m.scan.bytes, updates: updates}
	m.mode = jobsBrowsing
	send := m.funcs.Send
	go func() {
		// the dashboard lives as long as the process, so the send isn't cancelled from here
		outcome, err := send(context.Background(), dir, run, env, func(p JobProgress) { updates <- jobProgressMsg(p) })
		updates <- jobDoneMsg{outcome: outcome, err: err}
		close(updates)
	}()
	return m, waitJobCmd(updates)
}

// waits for the next word from a job in flight
func waitJobCmd(updates chan tea.Msg) tea.Cmd {
	return func() tea.Msg {
		msg, ok := <-updates
		if !ok {
			return nil
		}
		return msg
	}
}

// the env a form would send, for showing on the confirm line, e.g. "python 3.12" or "no env"
func envLabel(e *wire.Env) string {
	if e == nil {
		return "no env"
	}
	return fmt.Sprintf("%s %s", e.Kind, e.Version)
}
