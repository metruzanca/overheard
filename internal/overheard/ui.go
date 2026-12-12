package overheard

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"sync/atomic"

	"codeberg.org/puregotk/puregotk/v4/adw"
	"codeberg.org/puregotk/puregotk/v4/glib"
	"codeberg.org/puregotk/puregotk/v4/gtk"
	"codeberg.org/puregotk/puregotk/v4/pango"
)

type ui struct {
	app *App
	win *adw.ApplicationWindow

	status       *gtk.Label
	elapsed      *gtk.Label
	micLabel     *gtk.Label
	systemLabel  *gtk.Label
	toggleButton *gtk.Button
	progress     *gtk.ProgressBar
	progressText *gtk.Label

	stack      *adw.ViewStack
	list       *gtk.ListBox
	rows       []sessionSummary
	title      *gtk.Label
	buffer     *gtk.TextBuffer
	mediaSlot  *gtk.Box
	playButton *gtk.Button
	controls   *gtk.MediaControls
	media      *gtk.MediaFile
	reveal     *gtk.Button
	retry      *gtk.Button
	delete     *gtk.Button

	keep       []any
	selected   *sessionSummary
	mediaDir   string
	playDir    string
	playPath   string
	renderedID string
	renderedSt string
	rec        *recorder
	sess       *session
	ticks      int
	restoring  bool
	hasError   bool
	timer      uint32
	dead       atomic.Bool
}

func buildUI(app *App, gapp *adw.Application) *ui {
	u := &ui{app: app}

	win := adw.NewApplicationWindow(&gapp.Application)
	win.SetTitle("Overheard")
	win.SetDefaultSize(960, 640)

	stack := adw.NewViewStack()
	u.stack = stack
	stack.AddTitledWithIcon(u.buildRecordPage(), "record", "Record", "audio-input-microphone-symbolic")
	stack.AddTitledWithIcon(&u.buildSessionsPage().Widget, "sessions", "Sessions", "document-open-recent-symbolic")

	switcher := adw.NewViewSwitcher()
	switcher.SetStack(stack)

	header := adw.NewHeaderBar()
	header.SetTitleWidget(&switcher.Widget)
	header.PackEnd(&buildMenuButton().Widget)

	toolbar := adw.NewToolbarView()
	toolbar.AddTopBar(&header.Widget)
	toolbar.SetContent(&stack.Widget)

	win.SetContent(&toolbar.Widget)
	u.win = win

	u.installTimer()
	go u.showDefaultDevices()
	return u
}

// idle runs fn on the GTK main loop, unless the window has already been
// destroyed. Callers may run on any goroutine.
func (u *ui) idle(fn func()) {
	idle(func() {
		if u.dead.Load() {
			return
		}
		fn()
	})
}

// destroy tears the window down and drops the widget tree so a closed window
// costs nothing while the tray keeps the app alive.
func (u *ui) destroy() {
	if u.dead.Swap(true) {
		return
	}
	if u.timer != 0 {
		glib.SourceRemove(u.timer)
		u.timer = 0
	}
	u.dropMedia()
	u.controls = nil
	u.buffer = nil
	u.rows = nil
	u.keep = nil
	if u.win != nil {
		u.win.Destroy()
		u.win = nil
	}
	// The widget tree and the Go wrappers are now garbage. Force a collection
	// and hand the pages back to the OS.
	go debug.FreeOSMemory()
}

// scheduleRefresh refreshes the session list from the main loop. App code and
// worker goroutines call this so the widget work stays on the GTK thread.
func (u *ui) scheduleRefresh() {
	u.idle(u.refreshSessions)
}

// play creates the media pipeline on first use and starts the selected
// recording. This is the only place that touches GtkMediaFile, so browsing
// sessions never pays for it.
func (u *ui) play() {
	if u.playPath == "" {
		return
	}
	if u.media == nil || u.mediaDir != u.playDir {
		u.setupMedia(u.playPath, u.playDir, true)
		return
	}
	u.media.Play()
}

func (u *ui) setupMedia(path, dir string, autoplay bool) {
	if u.media != nil {
		u.media.Pause()
	}
	u.media = gtk.NewMediaFileForFilename(path)
	u.media.SetLoop(false)
	u.mediaDir = dir
	if u.controls == nil {
		u.controls = gtk.NewMediaControls(&u.media.MediaStream)
		u.controls.SetHexpand(true)
		u.mediaSlot.Append(&u.controls.Widget)
	} else {
		u.controls.SetMediaStream(&u.media.MediaStream)
	}
	u.controls.SetVisible(true)
	u.playButton.SetVisible(false)
	if autoplay {
		u.media.Play()
	}
}

// dropMedia stops playback and releases the stream so the player state does
// not outlive the window.
func (u *ui) dropMedia() {
	if u.media != nil {
		u.media.Pause()
		u.media = nil
	}
	u.mediaDir = ""
	if u.controls != nil {
		u.controls.SetVisible(false)
	}
}

func (u *ui) buildRecordPage() *gtk.Widget {
	page := gtk.NewBox(gtk.OrientationVerticalValue, 16)
	page.SetHalign(gtk.AlignCenterValue)
	page.SetValign(gtk.AlignCenterValue)
	page.SetMarginTop(24)
	page.SetMarginBottom(24)
	page.SetMarginStart(24)
	page.SetMarginEnd(24)

	u.status = gtk.NewLabel("Idle")
	u.status.AddCssClass("title-1")
	page.Append(&u.status.Widget)

	u.elapsed = gtk.NewLabel("0:00")
	u.elapsed.AddCssClass("title-2")
	u.elapsed.AddCssClass("numeric")
	u.elapsed.SetVisible(false)
	page.Append(&u.elapsed.Widget)

	devices := gtk.NewBox(gtk.OrientationVerticalValue, 6)
	devices.SetHalign(gtk.AlignCenterValue)
	u.micLabel = deviceRow(devices, "audio-input-microphone-symbolic", "Microphone")
	u.systemLabel = deviceRow(devices, "audio-volume-high-symbolic", "System audio")
	page.Append(&devices.Widget)

	u.toggleButton = gtk.NewButtonWithLabel("Start recording")
	u.toggleButton.AddCssClass("suggested-action")
	u.toggleButton.AddCssClass("pill")
	u.toggleButton.SetSizeRequest(240, -1)
	var onClicked func(gtk.Button)
	onClicked = func(gtk.Button) { go u.app.toggle() }
	u.keep = append(u.keep, &onClicked)
	u.toggleButton.ConnectClicked(&onClicked)
	page.Append(&u.toggleButton.Widget)

	u.progress = gtk.NewProgressBar()
	u.progress.SetShowText(false)
	u.progress.SetVisible(false)
	page.Append(&u.progress.Widget)

	u.progressText = gtk.NewLabel("")
	u.progressText.AddCssClass("dim-label")
	u.progressText.SetVisible(false)
	page.Append(&u.progressText.Widget)

	clamp := adw.NewClamp()
	clamp.SetMaximumSize(560)
	clamp.SetChild(&page.Widget)
	return &clamp.Widget
}

func (u *ui) buildSessionsPage() *gtk.Box {
	box := gtk.NewBox(gtk.OrientationHorizontalValue, 0)

	scroll := gtk.NewScrolledWindow()
	scroll.SetSizeRequest(320, -1)
	scroll.SetHexpand(false)
	list := gtk.NewListBox()
	list.AddCssClass("navigation-sidebar")
	u.list = list
	var onRowSelected func(gtk.ListBox, uintptr)
	onRowSelected = func(lb gtk.ListBox, _ uintptr) {
		if u.restoring {
			return
		}
		row := lb.GetSelectedRow()
		if row == nil {
			return
		}
		u.selectRow(int(row.GetIndex()))
	}
	u.keep = append(u.keep, &onRowSelected)
	list.ConnectRowSelected(&onRowSelected)
	scroll.SetChild(&list.Widget)
	box.Append(&scroll.Widget)

	box.Append(&gtk.NewSeparator(gtk.OrientationVerticalValue).Widget)

	detail := gtk.NewBox(gtk.OrientationVerticalValue, 10)
	detail.SetMarginTop(18)
	detail.SetMarginBottom(18)
	detail.SetMarginStart(18)
	detail.SetMarginEnd(18)
	detail.SetHexpand(true)

	u.title = gtk.NewLabel("Select a session")
	u.title.AddCssClass("title-4")
	u.title.SetXalign(0)
	u.title.SetEllipsize(pango.EllipsizeEndValue)
	detail.Append(&u.title.Widget)

	// The media pipeline is created on the first Play. Selecting a session
	// only records where its audio lives, so reading transcripts never loads
	// GStreamer or the graphics stack it drags in.
	u.mediaSlot = gtk.NewBox(gtk.OrientationVerticalValue, 0)
	detail.Append(&u.mediaSlot.Widget)

	u.playButton = gtk.NewButtonWithLabel("Play recording")
	u.playButton.AddCssClass("suggested-action")
	u.playButton.SetHalign(gtk.AlignStartValue)
	u.playButton.SetVisible(false)
	var onPlay func(gtk.Button)
	onPlay = func(gtk.Button) { u.play() }
	u.keep = append(u.keep, &onPlay)
	u.playButton.ConnectClicked(&onPlay)
	u.mediaSlot.Append(&u.playButton.Widget)

	textScroll := gtk.NewScrolledWindow()
	textScroll.SetVexpand(true)
	textView := gtk.NewTextView()
	u.buffer = textView.GetBuffer()
	textView.SetBuffer(u.buffer)
	textView.SetEditable(false)
	textView.SetCursorVisible(false)
	textView.SetWrapMode(gtk.WrapWordCharValue)
	textView.SetTopMargin(8)
	textView.SetLeftMargin(8)
	textView.SetRightMargin(8)
	textScroll.SetChild(&textView.Widget)
	detail.Append(&textScroll.Widget)

	actions := gtk.NewBox(gtk.OrientationHorizontalValue, 8)
	u.reveal = gtk.NewButtonWithLabel("Open folder")
	u.reveal.SetVisible(false)
	var onReveal func(gtk.Button)
	onReveal = func(gtk.Button) {
		if u.selected != nil {
			_ = exec.Command("gio", "open", u.selected.Dir).Start()
		}
	}
	u.keep = append(u.keep, &onReveal)
	u.reveal.ConnectClicked(&onReveal)
	actions.Append(&u.reveal.Widget)

	u.retry = gtk.NewButtonWithLabel("Transcribe")
	u.retry.AddCssClass("suggested-action")
	u.retry.SetVisible(false)
	var onRetry func(gtk.Button)
	onRetry = func(gtk.Button) {
		if u.selected != nil {
			go u.app.retry(u.selected.Dir)
		}
	}
	u.keep = append(u.keep, &onRetry)
	u.retry.ConnectClicked(&onRetry)
	actions.Append(&u.retry.Widget)

	u.delete = gtk.NewButtonWithLabel("Delete")
	u.delete.AddCssClass("destructive-action")
	u.delete.SetVisible(false)
	u.delete.SetTooltipText("Delete this session")
	var onDelete func(gtk.Button)
	onDelete = func(gtk.Button) {
		if u.selected != nil {
			u.confirmDelete(*u.selected)
		}
	}
	u.keep = append(u.keep, &onDelete)
	u.delete.ConnectClicked(&onDelete)
	actions.Append(&u.delete.Widget)

	detail.Append(&actions.Widget)

	box.Append(&detail.Widget)
	return box
}

func deviceRow(parent *gtk.Box, icon, caption string) *gtk.Label {
	row := gtk.NewBox(gtk.OrientationHorizontalValue, 8)
	row.SetHalign(gtk.AlignCenterValue)

	img := gtk.NewImageFromIconName(icon)
	img.SetPixelSize(16)
	row.Append(&img.Widget)

	cap := gtk.NewLabel(caption)
	cap.AddCssClass("dim-label")
	row.Append(&cap.Widget)

	name := gtk.NewLabel("resolving")
	name.SetEllipsize(3)
	row.Append(&name.Widget)

	parent.Append(&row.Widget)
	return name
}

func (u *ui) installTimer() {
	cb := glib.SourceFunc(func(uintptr) bool {
		u.tick()
		return true
	})
	u.keep = append(u.keep, &cb)
	u.timer = glib.TimeoutAdd(500, &cb, 0)
}

func (u *ui) tick() {
	if u.dead.Load() {
		return
	}
	u.ticks++
	if u.rec != nil {
		u.elapsed.SetLabel(formatClock(u.rec.elapsedMs()))
	}
	if u.ticks%4 == 0 && u.stack.GetVisibleChildName() == "sessions" {
		u.refreshSessions()
	}
}

func (u *ui) showDefaultDevices() {
	mic, sink, err := resolveDefaults(u.app.ctx)
	if err != nil {
		return
	}
	u.setDevice(originMic, mic)
	u.setDevice(originSystem, sink)
}

func (u *ui) setDevice(origin string, dev audioDevice) {
	u.idle(func() {
		label := u.micLabel
		if origin == originSystem {
			label = u.systemLabel
		}
		text := prettyDeviceName(dev.Name)
		if deviceMuted(u.app.ctx, dev) {
			text += " (muted)"
		}
		label.SetLabel(text)
		label.SetTooltipText(dev.Name)
	})
}

func (u *ui) setRecording(s *session, r *recorder) {
	u.idle(func() {
		u.rec = r
		u.sess = s
		u.status.SetLabel("Recording")
		u.elapsed.SetLabel("0:00")
		u.elapsed.SetVisible(true)
		u.toggleButton.SetLabel("Stop recording")
		u.toggleButton.RemoveCssClass("suggested-action")
		u.toggleButton.AddCssClass("destructive-action")
		u.toggleButton.SetSensitive(true)
		u.setProgressVisible(false)
	})
}

func (u *ui) setIdle() {
	u.idle(func() {
		u.rec = nil
		u.sess = nil
		u.status.SetLabel("Idle")
		u.hasError = false
		u.elapsed.SetVisible(false)
		u.toggleButton.SetLabel("Start recording")
		u.toggleButton.RemoveCssClass("destructive-action")
		u.toggleButton.AddCssClass("suggested-action")
		u.toggleButton.SetSensitive(true)
	})
}

func (u *ui) setBusy(busy bool, msg string) {
	u.idle(func() {
		u.toggleButton.SetSensitive(!busy)
		u.retry.SetSensitive(!busy)
		if busy {
			u.hasError = false
			u.status.SetLabel("Working")
			u.setProgressVisible(true)
			u.setProgress(0, msg)
			return
		}
		u.setProgressVisible(false)
		if u.rec == nil && !u.hasError {
			u.setIdle()
		}
	})
}

func (u *ui) setProgress(frac float64, msg string) {
	u.idle(func() {
		if frac < 0 {
			frac = 0
		}
		if frac > 1 {
			frac = 1
		}
		u.progress.SetFraction(frac)
		if msg != "" {
			u.progressText.SetLabel(msg)
		}
	})
}

func (u *ui) setProgressVisible(visible bool) {
	u.progress.SetVisible(visible)
	u.progressText.SetVisible(visible)
	u.progressText.RemoveCssClass("error")
	u.progressText.AddCssClass("dim-label")
}

func (u *ui) showError(msg string) {
	u.idle(func() {
		u.hasError = true
		u.status.SetLabel("Something went wrong")
		u.progress.SetVisible(false)
		u.progressText.RemoveCssClass("dim-label")
		u.progressText.AddCssClass("error")
		u.progressText.SetLabel(msg)
		u.progressText.SetVisible(true)
		u.progressText.SetWrap(true)
		u.toggleButton.SetSensitive(true)
	})
}

func (u *ui) refreshSessions() {
	if u.dead.Load() {
		return
	}
	if u.media != nil && u.media.GetPlaying() {
		return
	}
	summaries, err := loadSessions(u.app.sessionsDir)
	if err != nil {
		return
	}
	u.rows = summaries
	u.list.RemoveAll()
	for _, s := range summaries {
		u.list.Append(&u.buildRow(s).Widget)
	}
	if u.selected == nil {
		return
	}
	for i, s := range summaries {
		if s.Dir != u.selected.Dir {
			continue
		}
		if row := u.list.GetRowAtIndex(int32(i)); row != nil {
			u.restoring = true
			u.list.SelectRow(row)
			u.restoring = false
		}
		// Refresh the pane in place. The summary may have changed from
		// pending to done while the row stayed selected.
		u.showDetail(s)
		return
	}
	// The selected session disappeared; clear the detail pane.
	u.clearDetail()
}

func (u *ui) clearDetail() {
	u.selected = nil
	u.renderedID = ""
	u.renderedSt = ""
	u.dropMedia()
	u.playDir = ""
	u.playPath = ""
	u.title.SetLabel("Select a session")
	u.buffer.SetText("", -1)
	u.playButton.SetVisible(false)
	u.retry.SetVisible(false)
	u.reveal.SetVisible(false)
	u.delete.SetVisible(false)
}

func (u *ui) confirmDelete(s sessionSummary) {
	dialog := adw.NewMessageDialog(&u.win.Window,
		"Delete session?",
		"The audio and transcript from "+s.StartedAt.Format("2006-01-02 15:04")+" will be removed. This cannot be undone.")
	dialog.AddResponse("cancel", "Cancel")
	dialog.AddResponse("delete", "Delete")
	dialog.SetResponseAppearance("delete", adw.ResponseDestructiveValue)
	dialog.SetDefaultResponse("cancel")
	dialog.SetCloseResponse("cancel")
	dialog.SetModal(true)
	dialog.SetTransientFor(&u.win.Window)

	var onResponse func(adw.MessageDialog, string)
	onResponse = func(_ adw.MessageDialog, id string) {
		dialog.Close()
		if id != "delete" {
			return
		}
		if s.Dir == u.mediaDir {
			u.dropMedia()
		}
		if err := u.app.deleteSession(s.Dir); err != nil {
			u.showError(err.Error())
			return
		}
		if u.selected != nil && u.selected.Dir == s.Dir {
			u.clearDetail()
		}
		u.refreshSessions()
	}
	dialog.ConnectResponse(&onResponse)
	u.keep = append(u.keep, &onResponse, dialog)
	dialog.Present()
}

func (u *ui) buildRow(s sessionSummary) *gtk.ListBoxRow {
	row := gtk.NewListBoxRow()
	box := gtk.NewBox(gtk.OrientationVerticalValue, 2)
	box.SetMarginTop(8)
	box.SetMarginBottom(8)
	box.SetMarginStart(10)
	box.SetMarginEnd(10)

	head := gtk.NewBox(gtk.OrientationHorizontalValue, 6)
	when := gtk.NewLabel(s.StartedAt.Format("Mon 15:04"))
	when.AddCssClass("caption-heading")
	when.SetXalign(0)
	when.SetHexpand(true)
	head.Append(&when.Widget)
	state := gtk.NewLabel(statusLabel(s))
	state.AddCssClass("caption")
	state.AddCssClass("dim-label")
	head.Append(&state.Widget)
	box.Append(&head.Widget)

	line := s.Snippet
	if line == "" {
		line = s.ID
	}
	if len(line) > 70 {
		line = line[:70] + "..."
	}
	snippet := gtk.NewLabel(line)
	snippet.SetXalign(0)
	snippet.SetEllipsize(pango.EllipsizeEndValue)
	snippet.AddCssClass("dim-label")
	box.Append(&snippet.Widget)

	row.SetChild(&box.Widget)
	return row
}

func statusLabel(s sessionSummary) string {
	switch s.Status {
	case statusDone:
		return formatDuration(s.DurationMs)
	case statusRecording:
		return "recording"
	case statusFailed:
		return "needs retry"
	case statusInterrupted:
		return "interrupted, needs retry"
	case statusPending:
		return "pending"
	case statusFinalizing, statusTranscribing:
		return "processing"
	default:
		return s.Status
	}
}

func (u *ui) selectRow(index int) {
	if index < 0 || index >= len(u.rows) {
		return
	}
	s := u.rows[index]
	u.selected = &s
	u.renderedID = ""
	u.showDetail(s)
}

// showDetail fills the right pane for a session. It is called both when the
// selection changes and when the list refreshes, so it must not disturb
// playback or re-render the same text twice.
func (u *ui) showDetail(s sessionSummary) {
	u.title.SetLabel(s.StartedAt.Format("2006-01-02 15:04"))
	u.reveal.SetVisible(true)
	u.retry.SetVisible(s.Status != statusDone || !s.HasText)
	u.delete.SetVisible(true)
	if ok, why := u.app.canDelete(s.Dir); ok {
		u.delete.SetSensitive(true)
		u.delete.SetTooltipText("Delete this session")
	} else {
		u.delete.SetSensitive(false)
		u.delete.SetTooltipText(why)
	}

	mix := filepath.Join(s.Dir, "mix.opus")
	playable := s.HasAudio && fileExists(mix)
	u.playDir = s.Dir
	u.playPath = ""
	if playable {
		u.playPath = mix
	}
	// Until the first Play there is no pipeline and no controls, so offer a
	// button. Once the pipeline exists, keep the controls around for any
	// playable session and just swap the stream.
	if u.controls == nil {
		u.playButton.SetVisible(playable)
	} else if playable {
		if u.mediaDir != s.Dir {
			u.setupMedia(mix, s.Dir, false)
		}
		u.controls.SetVisible(true)
		u.playButton.SetVisible(false)
	} else {
		if u.media != nil {
			u.media.Pause()
		}
		u.media = nil
		u.mediaDir = ""
		u.controls.SetVisible(false)
		u.playButton.SetVisible(false)
	}

	if u.renderedID == s.Dir && u.renderedSt == s.Status {
		return
	}
	u.renderedID = s.Dir
	u.renderedSt = s.Status

	if tf, err := readTranscript(filepath.Join(s.Dir, "transcript.json")); err == nil {
		u.buffer.SetText("", 0)
		var iter gtk.TextIter
		u.buffer.GetEndIter(&iter)
		u.buffer.InsertMarkup(&iter, renderTranscriptMarkup(tf), -1)
	} else if data, err := os.ReadFile(filepath.Join(s.Dir, "transcript.md")); err == nil {
		u.buffer.SetText(string(data), -1)
	} else if s.Error != "" {
		u.buffer.SetText(s.Error, -1)
	} else {
		u.buffer.SetText("No transcript yet.", -1)
	}
}

func (u *ui) present() {
	u.win.Present()
}

func (u *ui) winWidget() *adw.ApplicationWindow { return u.win }
