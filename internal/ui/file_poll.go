package ui

import (
	"errors"
	"os"
	"time"

	"sunbook/internal/editor"
	"sunbook/internal/text"
	"sunbook/internal/workspace"
)

type filePollState struct {
	disk       editor.DiskState
	lastFull   time.Time
	generation uint64
}
type fileCheckResult struct {
	doc      *editor.Document
	snapshot editor.Document
	buffer   *text.Buffer
	version  int
	poll     filePollState
	fresh    *editor.Document
	changed  bool
	err      error
}

func (a *App) checkFiles() { a.pollFiles(true) }
func (a *App) pollFiles(force bool) {
	a.pollOpenDocs(a.docs, force)
}

func (a *App) pollOpenDocs(targets []*editor.Document, force bool) {
	if a.fileCheck {
		a.fileCheckForce = a.fileCheckForce || force
		return
	}
	a.fileCheck = true
	now := time.Now()
	ws := a.workspace()
	store := ws.FileStore()
	checks := make([]fileCheckResult, 0, len(targets))
	reqs := make([]workspace.DiskInspectRequest, 0, len(targets))
	fullFlags := make([]bool, 0, len(targets))
	for _, d := range targets {
		if d == nil || d.Path == "" {
			continue
		}
		previous, ok := a.fileStates[d]
		if !ok || previous.generation != d.SaveGeneration() {
			previous = filePollState{disk: d.DiskState(), lastFull: now, generation: d.SaveGeneration()}
		}
		full := force || now.Sub(previous.lastFull) >= 30*time.Second
		checks = append(checks, fileCheckResult{doc: d, snapshot: *d, buffer: d.Buffer, version: d.Buffer.Version, poll: previous})
		reqs = append(reqs, workspace.DiskInspectRequest{Path: d.Path, Previous: previous.disk, Full: full})
		fullFlags = append(fullFlags, full)
	}
	go func() {
		var batch []workspace.DiskInspectResult
		var batchErr error
		if len(reqs) > 0 {
			batch, batchErr = ws.BatchInspectDisk(a.ctx, reqs)
		}
		for i := range checks {
			c := &checks[i]
			if batchErr != nil {
				// Avoid spamming transient remote disconnect errors on periodic polls.
				if !ws.Target().IsRemote {
					c.err = batchErr
				}
				continue
			}
			if i >= len(batch) {
				continue
			}
			res := batch[i]
			if fullFlags[i] {
				c.poll.lastFull = now
			}
			c.poll.disk = res.State
			if res.NotExist {
				c.changed = c.snapshot.Exists
			} else if res.Conflict {
				c.err = editor.ErrConflict
				continue
			} else if res.Error != "" {
				c.err = errors.New(res.Error)
				continue
			} else {
				c.changed = !c.snapshot.MatchesDisk(res.State)
			}
			if !c.changed {
				continue
			}
			c.fresh, c.err = editor.OpenWith(store, c.snapshot.Path)
			if c.err != nil {
				continue
			}
			// A second metadata check validates the reload entirely off the UI thread.
			final, err := store.InspectDisk(c.snapshot.Path, res.State, false)
			if errors.Is(err, os.ErrNotExist) && !c.fresh.Exists {
				continue
			}
			if err != nil || !res.State.SameMetadata(final) || !c.fresh.MatchesDisk(res.State) {
				c.err = editor.ErrConflict
			}
		}
		a.postQuiet(func() {
			a.fileCheck = false
			if a.fileStates == nil {
				a.fileStates = make(map[*editor.Document]filePollState)
			}
			for _, c := range checks {
				if c.doc.Buffer != c.buffer || c.doc.Buffer.Version != c.version || c.doc.Path != c.snapshot.Path || c.doc.SaveGeneration() != c.snapshot.SaveGeneration() {
					continue
				}
				open := false
				for _, d := range a.docs {
					if d == c.doc {
						open = true
						break
					}
				}
				if !open {
					continue
				}
				if c.err != nil {
					if !errors.Is(c.err, editor.ErrConflict) {
						a.notify("External change: " + c.err.Error())
					}
					continue
				}
				a.fileStates[c.doc] = c.poll
				if !c.changed {
					continue
				}
				if c.doc.Dirty() {
					a.onExternalDirtyDocConflict(c.doc)
					a.notify(c.doc.Name() + " changed on disk. Save will offer conflict resolution.")
					continue
				}
				if !c.fresh.Exists {
					a.notify(c.doc.Name() + " was removed on disk")
					continue
				}
				prevText := c.doc.Buffer.String()
				prevExists := c.doc.Exists
				*c.doc = *c.fresh
				c.doc.Buffer.Version = c.version + 1
				delete(a.fileStates, c.doc)
				for _, p := range a.editorPanes() {
					if v := p.ViewCache[c.doc]; v != nil {
						v.Clamp()
					}
				}
				a.reloadedDocument(c.doc)
				a.onExternalOpenDocReloaded(c.doc, prevText, prevExists, c.doc.Buffer.String())
				a.notify(c.doc.Name() + " reloaded")
			}
			if a.fileCheckForce {
				a.fileCheckForce = false
				a.pollFiles(true)
			}
		})
	}()
}
