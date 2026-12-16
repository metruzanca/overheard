//go:build !daemon

package overheard

import (
	"context"
	"errors"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync/atomic"

	"codeberg.org/puregotk/puregotk/v4/adw"
	"codeberg.org/puregotk/puregotk/v4/glib"
	"codeberg.org/puregotk/puregotk/v4/gobject"
	"codeberg.org/puregotk/puregotk/v4/gtk"
	"codeberg.org/puregotk/puregotk/v4/pango"
)

type ui struct {
	client      *rpcClient
	ctx         context.Context
	sessionsDir string
	quit        func()
	win         *adw.ApplicationWindow

	status           *gtk.Label
	elapsed          *gtk.Label
	micLabel         *gtk.Label
	systemLabel      *gtk.Label
	recordModel      *gtk.Label
	sessionNameEntry *gtk.Entry
	trayHint         *gtk.Label
	toggleButton     *gtk.Button
	progress         *gtk.ProgressBar
	progressText     *gtk.Label

	stack            *adw.ViewStack
	list             *gtk.ListBox
	rows             []sessionSummary
	title            *gtk.Label
	buffer           *gtk.TextBuffer
	detailStack      *gtk.Stack
	summaryBuf       *gtk.TextBuffer
	modelLabel       *gtk.Label
	mediaSlot        *gtk.Box
	controls         *gtk.MediaControls
	media            *gtk.MediaFile
	renameSessionBtn *gtk.Button
	reveal           *gtk.Button
	retry            *gtk.Button
	summarize        *gtk.Button
	delete           *gtk.Button
	actionsMenu      *gtk.MenuButton
	actionsPop       *gtk.Popover
	speakerBox       *gtk.Box
	speakerScroll    *gtk.ScrolledWindow

	micRow      *adw.ComboRow
	systemRow   *adw.ComboRow
	micDevices  []deviceInfo
	sinkDevices []deviceInfo
	micSel      uint32
	systemSel   uint32
	syncingDev  bool

	speakerGroup *adw.PreferencesGroup
	diarizeRow   *adw.SwitchRow
	diarizeOn    bool
	syncingDiar  bool
	diarizeBusy  bool
	echoRow      *adw.SwitchRow
	echoOn       bool
	syncingEcho  bool
	speakerChips []*gtk.Button
	speakerKeep  []any

	startupRow     *adw.SwitchRow
	startupOn      bool
	startupBusy    bool
	syncingStartup bool

	summaryRow      *gtk.Box
	summaryDrop     *gtk.DropDown
	summaryChoices  []summaryTemplate
	summaryReady    bool
	summarySelected string
	summarySyncing  bool

	summaryGroup         *adw.PreferencesGroup
	summaryBaseRow       *adw.EntryRow
	summaryModelRow      *adw.EntryRow
	summaryKeyRow        *adw.PasswordEntryRow
	summaryConfigSyncing bool
	summaryDirty         bool

	downloadedGroup   *adw.PreferencesGroup
	availableGroup    *adw.PreferencesGroup
	langGroup         *adw.PreferencesGroup
	langRow           *adw.ComboRow
	modelView         modelsView
	modelRows         map[string]*adw.ActionRow
	modelButtons      map[string]*gtk.Button
	modelUseButtons   map[string]*gtk.Button
	modelTrashButtons map[string]*gtk.Button
	modelSpinners     map[string]*gtk.Spinner
	downloadedRows    []*adw.ActionRow
	availableRows     []*adw.ActionRow
	lastModelDownload bool
	syncingModel      bool

	keep            []any
	selected        *sessionSummary
	mediaDir        string
	page            string
	renderedID      string
	renderedSt      string
	renderedBody    string
	renderedSummary string
	recording       bool
	busy            bool
	diarizeEnabled  bool
	trayAvailable   bool
	lastError       string
	statusErr       bool
	ticks           int
	restoring       bool
	hasError        bool
	timer           uint32
	dead            atomic.Bool
}

func buildUI(client *rpcClient, sessionsDir string, gapp *adw.Application) *ui {
	u := &ui{client: client, ctx: context.Background(), sessionsDir: sessionsDir}

	win := adw.NewApplicationWindow(&gapp.Application)
	win.SetTitle("Overheard")
	win.SetDefaultSize(960, 640)

	stack := adw.NewViewStack()
	u.stack = stack
	stack.AddTitledWithIcon(u.buildRecordPage(), "record", "Record", "audio-input-microphone-symbolic")
	stack.AddTitledWithIcon(&u.buildSessionsPage().Widget, "sessions", "Sessions", "document-open-recent-symbolic")
	stack.AddTitledWithIcon(u.buildSettingsPage(), "settings", "Settings", "emblem-system-symbolic")

	switcher := adw.NewViewSwitcher()
	switcher.SetStack(stack)

	// The player is only useful on the Sessions page. Release it when the
	// user leaves and rebuild it if they come back.
	u.page = stack.GetVisibleChildName()
	var onNotify func(gobject.Object, uintptr)
	onNotify = func(gobject.Object, uintptr) {
		if u.dead.Load() {
			return
		}
		name := u.stack.GetVisibleChildName()
		if name == u.page {
			return
		}
		u.page = name
		u.onPageChanged(name)
	}
	u.stack.ConnectNotify(&onNotify)
	u.keep = append(u.keep, &onNotify)

	header := adw.NewHeaderBar()
	header.SetTitleWidget(&switcher.Widget)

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
	u.saveSummaryConfig(true)
	if u.dead.Swap(true) {
		return
	}
	if u.timer != 0 {
		glib.SourceRemove(u.timer)
		u.timer = 0
	}
	u.releaseMedia()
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

// setupMedia prepares the player for one session. The controls are created on
// first use; after that the same widget gets a new stream. The pipeline is
// started by the controls, not here.
func (u *ui) setupMedia(path, dir string) {
	u.releaseMedia()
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
}

// releaseMedia stops the stream and drops every reference to it. puregotk
// wrappers are not unref'd by the Go GC, so the MediaFile must be released by
// hand or its GstPlay pipeline stays alive for the rest of the process.
func (u *ui) releaseMedia() {
	if u.media == nil && u.controls == nil {
		return
	}
	if u.media != nil {
		u.media.Pause()
		if u.controls != nil {
			u.controls.SetMediaStream(nil)
		}
		u.media.Unref()
		u.media = nil
	}
	u.mediaDir = ""
	if u.controls != nil {
		u.controls.SetVisible(false)
	}
}

// onPageChanged releases the player when the Sessions page is left and
// rebuilds it for the current selection when the page comes back.
func (u *ui) onPageChanged(name string) {
	if name != "settings" {
		u.saveSummaryConfig(true)
	}
	if name == "sessions" {
		if u.selected != nil {
			u.showDetail(*u.selected)
		}
		return
	}
	u.releaseMedia()
	// Drop the transcript text with the page. It is re-rendered from disk
	// when the selection comes back.
	u.buffer.SetText("", -1)
	if u.summaryBuf != nil {
		u.summaryBuf.SetText("", -1)
	}
	u.renderedID = ""
	u.renderedSt = ""
	u.renderedBody = ""
	u.renderedSummary = ""
	if name == "settings" {
		u.refreshSettingsPage()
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

	u.recordModel = gtk.NewLabel("")
	u.recordModel.AddCssClass("caption")
	u.recordModel.AddCssClass("dim-label")
	page.Append(&u.recordModel.Widget)

	u.sessionNameEntry = gtk.NewEntry()
	u.sessionNameEntry.SetPlaceholderText("Session name (optional)")
	u.sessionNameEntry.SetMaxLength(maxSessionNameRunes)
	u.sessionNameEntry.SetSizeRequest(280, -1)
	u.sessionNameEntry.SetHalign(gtk.AlignCenterValue)
	u.sessionNameEntry.SetTooltipText("Name this recording; shown in Sessions")
	page.Append(&u.sessionNameEntry.Widget)

	// The template chosen here is frozen into the session, so Stop can
	// summarize without another click.
	u.summaryRow = gtk.NewBox(gtk.OrientationHorizontalValue, 8)
	u.summaryRow.SetHalign(gtk.AlignCenterValue)
	u.summaryRow.SetVisible(false)
	summaryLabel := gtk.NewLabel("Summary")
	summaryLabel.AddCssClass("dim-label")
	u.summaryRow.Append(&summaryLabel.Widget)
	u.summaryDrop = gtk.NewDropDownFromStrings([]string{"No summary"})
	u.summaryDrop.SetTooltipText("Generate a summary when the recording stops")
	var onSummary func(gobject.Object, uintptr)
	onSummary = func(gobject.Object, uintptr) { u.summaryTemplateChanged() }
	u.summaryDrop.ConnectNotify(&onSummary)
	u.keep = append(u.keep, &onSummary)
	u.summaryRow.Append(&u.summaryDrop.Widget)
	page.Append(&u.summaryRow.Widget)

	// Deferring to the tray only works when the desktop has one. Say so when
	// it does not, because closing the window will then stop the recorder.
	u.trayHint = gtk.NewLabel("No tray icon on this desktop, so closing this window stops the recorder.")
	u.trayHint.AddCssClass("caption")
	u.trayHint.AddCssClass("dim-label")
	u.trayHint.SetWrap(true)
	u.trayHint.SetJustify(gtk.JustifyCenterValue)
	u.trayHint.SetVisible(false)
	page.Append(&u.trayHint.Widget)

	u.toggleButton = gtk.NewButtonWithLabel("Start recording")
	u.toggleButton.AddCssClass("suggested-action")
	u.toggleButton.AddCssClass("pill")
	u.toggleButton.SetSizeRequest(240, -1)
	var onClicked func(gtk.Button)
	onClicked = func(gtk.Button) { u.toggleRecording() }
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

// toggleRecording starts a recording with the name typed on the Record page,
// or stops the active one. It is shared by the button and Ctrl+R.
func (u *ui) toggleRecording() {
	if u.recording {
		go func() {
			if err := u.client.Toggle(); err != nil {
				u.idle(func() { u.showError(err.Error()) })
			}
		}()
		return
	}
	if u.busy {
		return
	}
	name := ""
	if u.sessionNameEntry != nil {
		name = u.sessionNameEntry.GetText()
	}
	go func() {
		if err := u.client.StartWithName(name); err != nil {
			u.idle(func() { u.showError(err.Error()) })
		}
	}()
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

	header := gtk.NewBox(gtk.OrientationHorizontalValue, 6)
	u.title = gtk.NewLabel("Select a session")
	u.title.AddCssClass("title-4")
	u.title.SetXalign(0)
	u.title.SetHexpand(true)
	u.title.SetEllipsize(pango.EllipsizeEndValue)
	header.Append(&u.title.Widget)

	u.actionsMenu = gtk.NewMenuButton()
	u.actionsMenu.SetIconName("view-more-symbolic")
	u.actionsMenu.SetTooltipText("Session actions")
	u.actionsMenu.AddCssClass("flat")
	u.actionsMenu.SetHalign(gtk.AlignEndValue)
	u.actionsMenu.SetValign(gtk.AlignCenterValue)
	u.actionsMenu.SetVisible(false)
	header.Append(&u.actionsMenu.Widget)
	detail.Append(&header.Widget)

	u.modelLabel = gtk.NewLabel("")
	u.modelLabel.AddCssClass("caption")
	u.modelLabel.AddCssClass("dim-label")
	u.modelLabel.SetXalign(0)
	detail.Append(&u.modelLabel.Widget)

	// Detected speakers are shown as chips so a name can be edited without
	// leaving the transcript. The horizontal scroll keeps a long row from
	// widening the window past the screen.
	u.speakerBox = gtk.NewBox(gtk.OrientationHorizontalValue, 6)
	u.speakerBox.SetVisible(false)
	u.speakerScroll = gtk.NewScrolledWindow()
	u.speakerScroll.SetPolicy(gtk.PolicyAutomaticValue, gtk.PolicyNeverValue)
	u.speakerScroll.SetPropagateNaturalWidth(false)
	u.speakerScroll.SetPropagateNaturalHeight(false)
	u.speakerScroll.SetChild(&u.speakerBox.Widget)
	u.speakerScroll.SetVisible(false)
	detail.Append(&u.speakerScroll.Widget)

	// The media controls are built for the first playable session and then
	// reused. Switching pages releases their stream.
	u.mediaSlot = gtk.NewBox(gtk.OrientationVerticalValue, 0)
	detail.Append(&u.mediaSlot.Widget)

	u.detailStack = gtk.NewStack()
	u.detailStack.SetVexpand(true)

	textScroll := gtk.NewScrolledWindow()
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
	u.detailStack.AddTitled(&textScroll.Widget, "transcript", "Transcript")

	summaryScroll := gtk.NewScrolledWindow()
	summaryView := gtk.NewTextView()
	u.summaryBuf = summaryView.GetBuffer()
	summaryView.SetBuffer(u.summaryBuf)
	summaryView.SetEditable(false)
	summaryView.SetCursorVisible(false)
	summaryView.SetWrapMode(gtk.WrapWordCharValue)
	summaryView.SetTopMargin(8)
	summaryView.SetLeftMargin(8)
	summaryView.SetRightMargin(8)
	summaryScroll.SetChild(&summaryView.Widget)
	u.detailStack.AddTitled(&summaryScroll.Widget, "summary", "Summary")

	detailSwitch := gtk.NewStackSwitcher()
	detailSwitch.SetStack(u.detailStack)
	detailSwitch.SetHalign(gtk.AlignStartValue)
	detail.Append(&detailSwitch.Widget)
	detail.Append(&u.detailStack.Widget)

	actions := gtk.NewBox(gtk.OrientationVerticalValue, 2)
	actions.SetMarginTop(6)
	actions.SetMarginBottom(6)
	actions.SetMarginStart(6)
	actions.SetMarginEnd(6)
	u.renameSessionBtn = gtk.NewButtonWithLabel("Rename session")
	u.renameSessionBtn.AddCssClass("flat")
	u.renameSessionBtn.SetHalign(gtk.AlignFillValue)
	u.renameSessionBtn.SetVisible(false)
	var onRenameSession func(gtk.Button)
	onRenameSession = func(gtk.Button) {
		if u.actionsPop != nil {
			u.actionsPop.Popdown()
		}
		if u.selected != nil {
			u.promptRenameSession(*u.selected)
		}
	}
	u.keep = append(u.keep, &onRenameSession)
	u.renameSessionBtn.ConnectClicked(&onRenameSession)
	actions.Append(&u.renameSessionBtn.Widget)

	u.reveal = gtk.NewButtonWithLabel("Open folder")
	u.reveal.AddCssClass("flat")
	u.reveal.SetHalign(gtk.AlignFillValue)
	u.reveal.SetVisible(false)
	var onReveal func(gtk.Button)
	onReveal = func(gtk.Button) {
		if u.actionsPop != nil {
			u.actionsPop.Popdown()
		}
		if u.selected != nil {
			_ = exec.Command("gio", "open", u.selected.Dir).Start()
		}
	}
	u.keep = append(u.keep, &onReveal)
	u.reveal.ConnectClicked(&onReveal)
	actions.Append(&u.reveal.Widget)

	u.retry = gtk.NewButtonWithLabel("Transcribe")
	u.retry.AddCssClass("flat")
	u.retry.SetHalign(gtk.AlignFillValue)
	u.retry.SetVisible(false)
	var onRetry func(gtk.Button)
	onRetry = func(gtk.Button) {
		if u.actionsPop != nil {
			u.actionsPop.Popdown()
		}
		if u.selected != nil {
			u.promptRetranscribe()
		}
	}
	u.keep = append(u.keep, &onRetry)
	u.retry.ConnectClicked(&onRetry)
	actions.Append(&u.retry.Widget)

	u.summarize = gtk.NewButtonWithLabel("Summarize")
	u.summarize.AddCssClass("flat")
	u.summarize.SetHalign(gtk.AlignFillValue)
	u.summarize.SetVisible(false)
	var onSummarize func(gtk.Button)
	onSummarize = func(gtk.Button) {
		if u.actionsPop != nil {
			u.actionsPop.Popdown()
		}
		if u.selected != nil {
			u.promptSummarize()
		}
	}
	u.keep = append(u.keep, &onSummarize)
	u.summarize.ConnectClicked(&onSummarize)
	actions.Append(&u.summarize.Widget)

	u.delete = gtk.NewButtonWithLabel("Delete")
	u.delete.AddCssClass("destructive-action")
	u.delete.SetHalign(gtk.AlignFillValue)
	u.delete.SetVisible(false)
	u.delete.SetTooltipText("Delete this session")
	var onDelete func(gtk.Button)
	onDelete = func(gtk.Button) {
		if u.actionsPop != nil {
			u.actionsPop.Popdown()
		}
		if u.selected != nil {
			u.confirmDelete(*u.selected)
		}
	}
	u.keep = append(u.keep, &onDelete)
	u.delete.ConnectClicked(&onDelete)
	actions.Append(&u.delete.Widget)

	u.actionsPop = gtk.NewPopover()
	u.actionsPop.SetChild(&actions.Widget)
	u.actionsMenu.SetPopover(u.actionsPop)

	box.Append(&detail.Widget)
	return box
}

func (u *ui) buildSettingsPage() *gtk.Widget {
	page := adw.NewPreferencesPage()

	general := adw.NewPreferencesGroup()
	general.SetTitle("General")
	u.startupRow = adw.NewSwitchRow()
	u.startupRow.SetTitle("Open on Startup")
	u.startupRow.SetSubtitle("Start the tray daemon when you log in.")
	var onStartup func(gobject.Object, uintptr)
	onStartup = func(gobject.Object, uintptr) { u.startupChanged() }
	u.startupRow.ConnectNotify(&onStartup)
	u.keep = append(u.keep, &onStartup)
	general.Add(&u.startupRow.Widget)
	page.Add(general)

	group := adw.NewPreferencesGroup()
	group.SetTitle("Audio devices")
	group.SetDescription("Automatic follows the desktop defaults and keeps following changes. A chosen device applies to the current recording from the next part.")

	u.micRow = adw.NewComboRow()
	u.micRow.SetTitle("Microphone")
	var onMic func(gobject.Object, uintptr)
	onMic = func(gobject.Object, uintptr) { u.deviceChanged(originMic) }
	u.micRow.ConnectNotify(&onMic)
	u.keep = append(u.keep, &onMic)
	group.Add(&u.micRow.Widget)

	u.systemRow = adw.NewComboRow()
	u.systemRow.SetTitle("System audio")
	var onSystem func(gobject.Object, uintptr)
	onSystem = func(gobject.Object, uintptr) { u.deviceChanged(originSystem) }
	u.systemRow.ConnectNotify(&onSystem)
	u.keep = append(u.keep, &onSystem)
	group.Add(&u.systemRow.Widget)

	u.echoRow = adw.NewSwitchRow()
	u.echoRow.SetTitle("Reduce microphone echo")
	u.echoRow.SetSubtitle("Subtract system audio picked up by the microphone before mixing and recognition.")
	var onEcho func(gobject.Object, uintptr)
	onEcho = func(gobject.Object, uintptr) { u.echoChanged() }
	u.echoRow.ConnectNotify(&onEcho)
	u.keep = append(u.keep, &onEcho)
	group.Add(&u.echoRow.Widget)

	page.Add(group)

	u.speakerGroup = adw.NewPreferencesGroup()
	u.speakerGroup.SetTitle("Speaker identification")
	u.speakerGroup.SetDescription("Labels who spoke on the microphone and system tracks. The model pack is about 45 MB and downloads when you turn this on. Earlier transcripts gain labels when you re-transcribe them from Sessions.")
	u.diarizeRow = adw.NewSwitchRow()
	u.diarizeRow.SetTitle("Identify speakers")
	u.diarizeRow.SetSubtitle("Separates multiple voices on each track.")
	var onDiarize func(gobject.Object, uintptr)
	onDiarize = func(gobject.Object, uintptr) { u.diarizationChanged() }
	u.diarizeRow.ConnectNotify(&onDiarize)
	u.keep = append(u.keep, &onDiarize)
	u.speakerGroup.Add(&u.diarizeRow.Widget)
	if !speakerIdentificationEnabled {
		u.speakerGroup.SetVisible(false)
	}
	page.Add(u.speakerGroup)

	u.summaryGroup = adw.NewPreferencesGroup()
	u.summaryGroup.SetTitle("Meeting summaries")
	u.summaryGroup.SetDescription("Optional. After transcription, the text of the transcript is sent to an OpenAI-compatible chat completions endpoint you choose. Audio never leaves the machine. The key is stored in the app's config folder with owner-only permissions. Changes save as you type.")

	u.summaryBaseRow = adw.NewEntryRow()
	u.summaryBaseRow.SetTitle("Endpoint URL")
	u.summaryBaseRow.SetShowApplyButton(false)
	u.summaryGroup.Add(&u.summaryBaseRow.Widget)

	u.summaryModelRow = adw.NewEntryRow()
	u.summaryModelRow.SetTitle("Model")
	u.summaryModelRow.SetShowApplyButton(false)
	u.summaryGroup.Add(&u.summaryModelRow.Widget)

	u.summaryKeyRow = adw.NewPasswordEntryRow()
	u.summaryKeyRow.SetTitle("API key")
	u.summaryKeyRow.SetShowApplyButton(false)
	u.summaryGroup.Add(&u.summaryKeyRow.Widget)

	for _, row := range []*adw.EntryRow{u.summaryBaseRow, u.summaryModelRow, &u.summaryKeyRow.EntryRow} {
		var onNotify func(gobject.Object, uintptr)
		onNotify = func(gobject.Object, uintptr) { u.summaryConfigEdited() }
		row.ConnectNotify(&onNotify)
		u.keep = append(u.keep, &onNotify)

		var onActivated func(adw.EntryRow)
		onActivated = func(adw.EntryRow) { u.saveSummaryConfig(true) }
		row.ConnectEntryActivated(&onActivated)
		u.keep = append(u.keep, &onActivated)
	}
	page.Add(u.summaryGroup)

	templateGroup := adw.NewPreferencesGroup()
	templateGroup.SetTitle("Summary templates")
	templateGroup.SetDescription("The prompt behind each summary. Pick one on the Record page before a meeting when an API key is set, or from Summarize in Sessions.")
	for _, tpl := range builtinSummaryTemplates {
		row := adw.NewActionRow()
		row.SetTitle(tpl.Name)
		row.SetSubtitle(tpl.Description)
		row.SetSubtitleLines(2)
		templateGroup.Add(&row.Widget)
	}
	page.Add(templateGroup)

	u.downloadedGroup = adw.NewPreferencesGroup()
	u.downloadedGroup.SetTitle("Downloaded models")
	u.downloadedGroup.SetDescription("Choose Use to make a model active.")
	page.Add(u.downloadedGroup)

	u.availableGroup = adw.NewPreferencesGroup()
	u.availableGroup.SetTitle("Available to download")
	u.availableGroup.SetDescription("Models download on selection and can be removed later.")
	page.Add(u.availableGroup)

	u.langGroup = adw.NewPreferencesGroup()
	u.langGroup.SetTitle("Language")
	u.langRow = adw.NewComboRow()
	u.langRow.SetTitle("Recognition language")
	var onLang func(gobject.Object, uintptr)
	onLang = func(gobject.Object, uintptr) { u.languageChanged() }
	u.langRow.ConnectNotify(&onLang)
	u.keep = append(u.keep, &onLang)
	u.langGroup.Add(&u.langRow.Widget)
	page.Add(u.langGroup)

	aboutGroup := adw.NewPreferencesGroup()
	aboutRow := adw.NewActionRow()
	aboutRow.SetTitle("About Overheard")
	aboutRow.SetSubtitle("Version " + version)
	aboutButton := gtk.NewButtonWithLabel("About")
	aboutButton.AddCssClass("flat")
	var onAbout func(gtk.Button)
	onAbout = func(gtk.Button) { u.showAbout() }
	aboutButton.ConnectClicked(&onAbout)
	u.keep = append(u.keep, &onAbout)
	aboutRow.AddSuffix(&aboutButton.Widget)
	aboutGroup.Add(&aboutRow.Widget)
	page.Add(aboutGroup)
	return &page.Widget
}

// showAbout presents the application's about dialog.
func (u *ui) showAbout() {
	about := adw.NewAboutDialog()
	about.SetApplicationName("Overheard")
	about.SetApplicationIcon(appID)
	about.SetDeveloperName("Metru")
	about.SetVersion(version)
	about.SetWebsite("https://github.com/metruzanca/overheard")
	about.Present(&u.win.Widget)
}

// startupChanged applies the Open on Startup switch. The desktop portal may
// take a moment and may refuse, so the row is disabled while it decides and
// reverted when the answer is no.
func (u *ui) startupChanged() {
	if u.syncingStartup || u.startupBusy || u.startupRow == nil {
		return
	}
	enabled := u.startupRow.GetActive()
	if enabled == u.startupOn {
		return
	}
	u.startupOn = enabled
	u.startupBusy = true
	u.startupRow.SetSensitive(false)
	go func() {
		got, err := setAutostart(context.Background(), enabled)
		u.idle(func() {
			u.startupBusy = false
			u.startupRow.SetSensitive(true)
			if err != nil {
				u.setStartupState(!enabled)
				if errors.Is(err, errAutostartDenied) {
					u.showError("The desktop did not allow changing startup.")
				} else {
					u.showError("Could not change startup: " + err.Error())
				}
				return
			}
			// Reload first so a device or model change written by the daemon
			// is kept.
			cfg := loadSettings()
			cfg.OpenOnStartup = got
			if saveErr := cfg.save(); saveErr != nil {
				u.showError("Save settings: " + saveErr.Error())
			}
			u.setStartupState(got)
			if got != enabled {
				u.showError("The desktop did not allow changing startup.")
			}
		})
	}()
}

// setStartupState mirrors autostart into the row without re-triggering the
// switch handler.
func (u *ui) setStartupState(enabled bool) {
	u.syncingStartup = true
	u.startupOn = enabled
	u.startupRow.SetActive(enabled)
	u.syncingStartup = false
}

// refreshRecognition rebuilds the model cards from the daemon.
func (u *ui) refreshRecognition() {
	if u.downloadedGroup == nil {
		return
	}
	view, err := u.client.Models()
	if err != nil {
		u.showError("could not list models: " + err.Error())
		return
	}
	u.modelView = view
	for _, row := range u.downloadedRows {
		u.downloadedGroup.Remove(&row.Widget)
	}
	for _, row := range u.availableRows {
		u.availableGroup.Remove(&row.Widget)
	}
	u.downloadedRows = nil
	u.availableRows = nil
	u.modelRows = map[string]*adw.ActionRow{}
	u.modelButtons = map[string]*gtk.Button{}
	u.modelUseButtons = map[string]*gtk.Button{}
	u.modelTrashButtons = map[string]*gtk.Button{}
	u.modelSpinners = map[string]*gtk.Spinner{}

	downloaded, available := 0, 0
	for _, m := range view.Models {
		row := u.buildModelRow(view, m)
		u.modelRows[m.ID] = row
		if m.Installed {
			u.downloadedGroup.Add(&row.Widget)
			u.downloadedRows = append(u.downloadedRows, row)
			downloaded++
		} else {
			u.availableGroup.Add(&row.Widget)
			u.availableRows = append(u.availableRows, row)
			available++
		}
	}
	u.downloadedGroup.SetVisible(downloaded > 0)
	u.availableGroup.SetVisible(available > 0)
	u.fillLanguageCombo(view)
	u.lastModelDownload = view.Download.Running
}

func (u *ui) buildModelRow(view modelsView, m modelView) *adw.ActionRow {
	row := adw.NewActionRow()
	row.SetTitle(m.Name)

	size := m.Size
	if m.Installed {
		size = m.InstalledSize
	}
	sub := m.Description
	if m.Recommendation != "" {
		sub = "Recommended for " + m.Recommendation + " · " + sub
	}
	sub += "\n\n" + m.Languages + " · " + modelSizeLabel(size) +
		" · speed " + dotRating(m.Speed) + " · accuracy " + dotRating(m.Accuracy)
	row.SetSubtitle(sub)
	row.SetSubtitleLines(4)
	row.SetTooltipText(fmt.Sprintf("Speed %d of 5, accuracy %d of 5", m.Speed, m.Accuracy))

	if m.Installed {
		use := gtk.NewButtonWithLabel("Use")
		use.AddCssClass("suggested-action")
		use.SetSizeRequest(80, -1)
		if m.ID == view.Selected {
			use.SetLabel("Active")
			use.SetSensitive(false)
		}
		var onUse func(gtk.Button)
		onUse = func(gtk.Button) { u.activateModel(m) }
		use.ConnectClicked(&onUse)
		u.keep = append(u.keep, &onUse)
		row.AddSuffix(&use.Widget)
		u.modelUseButtons[m.ID] = use

		trash := gtk.NewButtonFromIconName("user-trash-symbolic")
		trash.AddCssClass("flat")
		trash.SetSizeRequest(34, -1)
		if m.ID == view.Selected {
			trash.SetSensitive(false)
			trash.SetTooltipText("The active model cannot be deleted")
		} else {
			trash.SetTooltipText("Delete model")
		}
		var onDelete func(gtk.Button)
		onDelete = func(gtk.Button) { u.confirmDeleteModel(m) }
		trash.ConnectClicked(&onDelete)
		u.keep = append(u.keep, &onDelete)
		row.AddSuffix(&trash.Widget)
		u.modelTrashButtons[m.ID] = trash
	} else {
		btn := gtk.NewButtonWithLabel("Download")
		btn.AddCssClass("flat")
		btn.SetSizeRequest(80, -1)
		var onDownload func(gtk.Button)
		onDownload = func(gtk.Button) { u.downloadModel(m.ID) }
		btn.ConnectClicked(&onDownload)
		u.keep = append(u.keep, &onDownload)
		row.AddSuffix(&btn.Widget)
		u.modelButtons[m.ID] = btn

		spinner := gtk.NewSpinner()
		spinner.SetSizeRequest(20, 20)
		spinner.SetVisible(false)
		spinner.SetTooltipText("Working on the model")
		slot := gtk.NewBox(gtk.OrientationHorizontalValue, 0)
		slot.SetSizeRequest(34, -1)
		slot.SetHalign(gtk.AlignCenterValue)
		slot.Append(&spinner.Widget)
		row.AddSuffix(&slot.Widget)
		u.modelSpinners[m.ID] = spinner
	}

	var onActivated func(adw.ActionRow)
	onActivated = func(adw.ActionRow) { u.activateModel(m) }
	row.ConnectActivated(&onActivated)
	u.keep = append(u.keep, &onActivated)
	return row
}

// fillLanguageCombo shows the language picker for the active model.
func (u *ui) fillLanguageCombo(view modelsView) {
	var sel *modelView
	for i := range view.Models {
		if view.Models[i].ID == view.Selected {
			sel = &view.Models[i]
			break
		}
	}
	if sel == nil || len(sel.Langs) == 0 {
		u.langGroup.SetVisible(false)
		return
	}
	u.langGroup.SetVisible(true)
	labels := make([]string, 0, len(sel.Langs))
	selIdx := uint32(0)
	for i, l := range sel.Langs {
		labels = append(labels, l.Name)
		if l.Code == view.Language {
			selIdx = uint32(i)
		}
	}
	u.syncingModel = true
	lst := gtk.NewStringList(labels)
	u.langRow.SetModel(lst)
	lst.Unref()
	u.langRow.SetSelected(selIdx)
	u.syncingModel = false
}

func (u *ui) languageChanged() {
	if u.syncingModel || u.langRow == nil || !u.langGroup.GetVisible() {
		return
	}
	id := u.modelView.Selected
	lang := u.selectedLangForRow()
	go func() {
		if err := u.client.SetModel(id, lang); err != nil {
			u.idle(func() { u.showError(err.Error()) })
		}
	}()
}

func (u *ui) selectedLangForRow() string {
	var sel *modelView
	for i := range u.modelView.Models {
		if u.modelView.Models[i].ID == u.modelView.Selected {
			sel = &u.modelView.Models[i]
			break
		}
	}
	if sel == nil {
		return ""
	}
	idx := u.langRow.GetSelected()
	if int(idx) >= len(sel.Langs) {
		return ""
	}
	return sel.Langs[idx].Code
}

func (u *ui) activateModel(m modelView) {
	if m.ID == u.modelView.Selected {
		return
	}
	if !m.Installed {
		u.downloadModel(m.ID)
		return
	}
	lang := languageFor(m, u.modelView.Language)
	go func() {
		if err := u.client.SetModel(m.ID, lang); err != nil {
			u.idle(func() { u.showError(err.Error()) })
			return
		}
		u.idle(func() {
			u.modelView.Language = lang
			u.setActiveModel(m.ID)
		})
	}()
}

// setActiveModel updates the Use/Active and trash buttons in place so
// switching models does not rebuild the cards.
func (u *ui) setActiveModel(id string) {
	u.modelView.Selected = id
	for _, mv := range u.modelView.Models {
		use := u.modelUseButtons[mv.ID]
		trash := u.modelTrashButtons[mv.ID]
		if use == nil {
			continue
		}
		if mv.ID == id {
			use.SetLabel("Active")
			use.SetSensitive(false)
			if trash != nil {
				trash.SetSensitive(false)
				trash.SetTooltipText("The active model cannot be deleted")
			}
		} else {
			use.SetLabel("Use")
			use.SetSensitive(true)
			if trash != nil {
				trash.SetSensitive(true)
				trash.SetTooltipText("Delete model")
			}
		}
	}
	u.fillLanguageCombo(u.modelView)
}

func dotRating(value int) string {
	if value < 0 {
		value = 0
	}
	if value > 5 {
		value = 5
	}
	return strings.Repeat("●", value) + strings.Repeat("○", 5-value)
}

func languageFor(m modelView, want string) string {
	for _, l := range m.Langs {
		if l.Code == want {
			return want
		}
	}
	if len(m.Langs) > 0 {
		return m.Langs[0].Code
	}
	return ""
}

func (u *ui) downloadModel(id string) {
	go func() {
		if err := u.client.DownloadModel(id); err != nil {
			u.idle(func() { u.showError(err.Error()) })
			return
		}
		u.idle(func() { u.refreshRecognition() })
	}()
}

func (u *ui) echoChanged() {
	if u.syncingEcho || u.echoRow == nil {
		return
	}
	enabled := u.echoRow.GetActive()
	if enabled == u.echoOn {
		return
	}
	u.echoOn = enabled
	go func() {
		err := u.client.SetEchoReduction(enabled)
		u.idle(func() {
			if err != nil {
				u.showError(err.Error())
				u.syncingEcho = true
				u.echoOn = !enabled
				u.echoRow.SetActive(!enabled)
				u.syncingEcho = false
			}
		})
	}()
}

func (u *ui) diarizationChanged() {
	if u.syncingDiar || u.diarizeRow == nil {
		return
	}
	enabled := u.diarizeRow.GetActive()
	if enabled == u.diarizeOn {
		return
	}
	u.diarizeOn = enabled
	u.diarizeBusy = true
	go func() {
		err := u.client.SetDiarization(enabled)
		u.idle(func() {
			u.diarizeBusy = false
			if err != nil {
				u.showError(err.Error())
				u.syncingDiar = true
				u.diarizeOn = !enabled
				u.diarizeRow.SetActive(!enabled)
				u.syncingDiar = false
				return
			}
			u.diarizeEnabled = enabled
		})
	}()
}

// syncDiarizationRow mirrors daemon state, including a background download,
// without re-triggering the switch handler.
func (u *ui) syncDiarizationRow(d diarizationView) {
	if u.diarizeRow == nil {
		return
	}
	if !u.syncingDiar && !u.diarizeBusy && u.diarizeRow.GetActive() != d.Enabled {
		u.syncingDiar = true
		u.diarizeOn = d.Enabled
		u.diarizeRow.SetActive(d.Enabled)
		u.syncingDiar = false
	}
	sub := "Separates multiple voices on each track."
	switch {
	case d.Download.Running:
		sub = fmt.Sprintf("Downloading speaker models, %d%%", int(d.Download.Progress*100))
	case d.Download.Error != "":
		sub = "Could not download speaker models: " + d.Download.Error
	case !d.Installed:
		sub = "Separates multiple voices on each track. The models download when this is on."
	}
	u.diarizeRow.SetSubtitle(sub)
}

func (u *ui) updateModelProgress() {
	if u.downloadedGroup == nil {
		return
	}
	view, err := u.client.Models()
	if err != nil {
		return
	}
	u.modelView = view
	u.syncDiarizationRow(view.Diarization)
	if view.Download.Running {
		id := view.Download.ID
		msg := fmt.Sprintf("Downloading %d%%", int(view.Download.Progress*100))
		if view.Download.Progress >= 1 {
			msg = "Installing model…"
		}
		if row := u.modelRows[id]; row != nil {
			row.SetSubtitle(msg)
		}
		if sp := u.modelSpinners[id]; sp != nil {
			sp.SetVisible(true)
			sp.Start()
		}
		if btn := u.modelButtons[id]; btn != nil {
			btn.SetSensitive(false)
		}
	}
	if u.lastModelDownload && !view.Download.Running {
		u.refreshRecognition()
		return
	}
	u.lastModelDownload = view.Download.Running
}

func (u *ui) confirmDeleteModel(m modelView) {
	dialog := adw.NewMessageDialog(&u.win.Window,
		"Delete model?",
		m.Name+" will be removed from disk. You can download it again later.")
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
		if err := u.client.DeleteModel(m.ID); err != nil {
			u.showError(err.Error())
			return
		}
		u.refreshRecognition()
	}
	dialog.ConnectResponse(&onResponse)
	u.keep = append(u.keep, &onResponse, dialog)
	dialog.Present()
}

func (u *ui) refreshSettingsPage() {
	if u.micRow == nil {
		return
	}
	dl, err := u.client.Devices()
	if err != nil {
		u.showError("could not list audio devices: " + err.Error())
		return
	}
	st, err := u.client.Settings()
	if err != nil {
		u.showError("could not read settings: " + err.Error())
		return
	}

	u.micDevices = make([]deviceInfo, 0, len(dl.Sources))
	for _, d := range dl.Sources {
		if !d.Monitor {
			u.micDevices = append(u.micDevices, d)
		}
	}
	u.sinkDevices = dl.Sinks

	u.syncingDev = true
	u.micSel = u.fillDeviceCombo(u.micRow, u.micDevices, st.MicSource, dl.DefaultSource)
	u.systemSel = u.fillDeviceCombo(u.systemRow, u.sinkDevices, st.SystemSink, dl.DefaultSink)
	u.syncingDev = false

	u.syncingEcho = true
	u.echoOn = !st.DisableEchoReduction
	u.echoRow.SetActive(u.echoOn)
	u.syncingEcho = false

	u.syncingDiar = true
	u.diarizeOn = st.Diarize
	u.diarizeRow.SetActive(st.Diarize)
	u.syncingDiar = false

	// Autostart is written by the window process, so settings.json is the
	// source of truth rather than the daemon's startup snapshot.
	u.setStartupState(loadSettings().OpenOnStartup)

	u.refreshRecognition()
	u.refreshSummaryConfig()
}

// refreshSummaryConfig mirrors the daemon's endpoint and template list into
// the record page picker and the settings rows. It never receives the key.
func (u *ui) refreshSummaryConfig() {
	if u.summaryDrop == nil {
		return
	}
	view, err := u.client.SummaryConfig()
	if err != nil {
		u.summaryReady = false
		if u.summaryRow != nil {
			u.summaryRow.SetVisible(false)
		}
		return
	}
	u.summaryReady = view.Ready
	choices := make([]summaryTemplate, 0, len(view.Templates)+1)
	choices = append(choices, summaryTemplate{ID: "", Name: "No summary"})
	choices = append(choices, view.Templates...)
	u.summaryChoices = choices
	labels := make([]string, 0, len(choices))
	selected := uint32(0)
	for i, t := range choices {
		labels = append(labels, t.Name)
		if t.ID == view.Template {
			selected = uint32(i)
		}
	}
	u.summarySyncing = true
	list := gtk.NewStringList(labels)
	u.summaryDrop.SetModel(list)
	list.Unref()
	u.summaryDrop.SetSelected(selected)
	u.summarySyncing = false
	u.summarySelected = view.Template
	u.summaryRow.SetVisible(view.Ready && view.APIKey != "")

	if u.summaryBaseRow != nil {
		u.summaryConfigSyncing = true
		u.summaryBaseRow.SetText(view.BaseURL)
		u.summaryModelRow.SetText(view.Model)
		u.summaryKeyRow.SetText(view.APIKey)
		u.summaryConfigSyncing = false
		u.summaryDirty = false
	}
	if u.selected != nil {
		u.showDetail(*u.selected)
	}
}

func (u *ui) summaryTemplateChanged() {
	if u.summarySyncing || u.summaryDrop == nil {
		return
	}
	idx := int(u.summaryDrop.GetSelected())
	id := ""
	if idx > 0 && idx < len(u.summaryChoices) {
		id = u.summaryChoices[idx].ID
	}
	if id == u.summarySelected {
		return
	}
	u.summarySelected = id
	go func() {
		if err := u.client.SetSummaryTemplate(id); err != nil {
			u.idle(func() {
				u.showError(err.Error())
				u.refreshSummaryConfig()
			})
		}
	}()
}

// setSummarySelection mirrors a template chosen elsewhere without firing the
// notify handler that would send it back.
func (u *ui) setSummarySelection(id string) {
	if u.summaryDrop == nil || id == u.summarySelected {
		return
	}
	idx := 0
	for i, t := range u.summaryChoices {
		if t.ID == id {
			idx = i
			break
		}
	}
	u.summarySyncing = true
	u.summaryDrop.SetSelected(uint32(idx))
	u.summarySyncing = false
	u.summarySelected = id
}

func (u *ui) summaryConfigEdited() {
	if u.summaryConfigSyncing {
		return
	}
	u.summaryDirty = true
}

// saveSummaryConfig writes the endpoint as the user types. Incomplete values
// are left alone until they can parse, so a half-typed URL never raises an
// error. force is set on Enter, page changes and window close, where one clear
// message is better than silently keeping the old endpoint.
func (u *ui) saveSummaryConfig(force bool) {
	if !u.summaryDirty || u.summaryBaseRow == nil {
		return
	}
	base := strings.TrimSpace(u.summaryBaseRow.GetText())
	model := strings.TrimSpace(u.summaryModelRow.GetText())
	key := u.summaryKeyRow.GetText()

	if base != "" || model != "" {
		valid := base != "" && model != "" && validateSummaryURL(base) == nil
		if !valid {
			if !force {
				return
			}
			u.summaryDirty = false
			u.showError("Set an http or https endpoint URL and a model, or clear both to turn summaries off.")
			return
		}
	}
	u.summaryDirty = false
	if force {
		if err := u.client.SetSummaryConfig(base, model, key); err != nil {
			u.showError(err.Error())
		}
		return
	}
	go func() {
		if err := u.client.SetSummaryConfig(base, model, key); err != nil {
			u.idle(func() { u.showError(err.Error()) })
		}
	}()
}

// fillDeviceCombo rebuilds one combo. Index 0 is Automatic; the rest map to
// devices. It returns the selected index.
func (u *ui) fillDeviceCombo(row *adw.ComboRow, devices []deviceInfo, selected, defaultName string) uint32 {
	labels := make([]string, 0, len(devices)+1)
	labels = append(labels, "Automatic")
	seen := map[string]int{"Automatic": 1}
	for _, d := range devices {
		label := d.Description
		if seen[label] > 0 && label != "" {
			label = fmt.Sprintf("%s (%s)", label, d.Name)
		}
		seen[label]++
		labels = append(labels, label)
	}

	model := gtk.NewStringList(labels)
	row.SetModel(model)
	model.Unref()

	idx := uint32(0)
	if selected != "" {
		for i, d := range devices {
			if d.Name == selected {
				idx = uint32(i + 1)
				break
			}
		}
	}
	if selected != "" && idx == 0 {
		row.SetSubtitle("Saved device is missing, using " + prettyDeviceName(defaultName))
	} else {
		row.SetSubtitle("Default: " + prettyDeviceName(defaultName))
	}
	row.SetSelected(idx)
	return idx
}

func (u *ui) deviceChanged(origin string) {
	if u.syncingDev || u.micRow == nil || u.systemRow == nil {
		return
	}
	micIdx, systemIdx := u.micRow.GetSelected(), u.systemRow.GetSelected()
	if origin == originMic && micIdx == u.micSel {
		return
	}
	if origin == originSystem && systemIdx == u.systemSel {
		return
	}
	u.micSel, u.systemSel = micIdx, systemIdx
	mic, system := u.selectedDevices()
	go func() {
		if err := u.client.SetDevices(mic, system); err != nil {
			u.idle(func() { u.showError(err.Error()) })
		}
	}()
}

func (u *ui) selectedDevices() (mic, system string) {
	if idx := u.micRow.GetSelected(); idx > 0 && int(idx) <= len(u.micDevices) {
		mic = u.micDevices[idx-1].Name
	}
	if idx := u.systemRow.GetSelected(); idx > 0 && int(idx) <= len(u.sinkDevices) {
		system = u.sinkDevices[idx-1].Name
	}
	return mic, system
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
	if st, err := u.client.Status(); err != nil {
		if !u.statusErr {
			u.statusErr = true
			u.showError("lost connection to the daemon: " + err.Error())
			if u.quit != nil {
				u.quit()
			}
		}
	} else {
		u.statusErr = false
		u.applyStatus(st)
	}
	if u.ticks%4 == 0 && u.stack.GetVisibleChildName() == "sessions" {
		u.refreshSessions()
	}
	if u.stack.GetVisibleChildName() == "settings" && u.ticks%2 == 0 {
		u.updateModelProgress()
	}
	if u.summaryDirty {
		u.saveSummaryConfig(false)
	}
}

// applyStatus mirrors the daemon state into the widgets. It runs on the main
// loop, so it touches widgets directly.
func (u *ui) applyStatus(st Status) {
	wasRecording := u.recording
	if st.Tray != u.trayAvailable {
		u.trayAvailable = st.Tray
		u.trayHint.SetVisible(!st.Tray)
	}
	if u.diarizeEnabled != st.Diarize {
		u.diarizeEnabled = st.Diarize
	}
	if st.Model != "" {
		name := st.Model
		if m, ok := modelByID(st.Model); ok {
			name = m.Name
		}
		text := "Model: " + name
		if u.recordModel.GetLabel() != text {
			u.recordModel.SetLabel(text)
			u.recordModel.SetTooltipText("Selected in Settings › Downloaded models")
		}
	}
	if u.summaryRow != nil {
		if st.SummaryReady != u.summaryReady {
			u.summaryReady = st.SummaryReady
			if u.selected != nil {
				u.showDetail(*u.selected)
			}
		}
		// Automatic summaries need a key, so the record page hides its
		// template picker without one. Manual summaries from Sessions stay
		// available for a keyless local server.
		showRow := st.SummaryReady && st.SummaryKeySet
		if u.summaryRow.GetVisible() != showRow {
			u.summaryRow.SetVisible(showRow)
		}
	}
	if u.summaryDrop != nil && st.SummaryTemplate != u.summarySelected {
		u.setSummarySelection(st.SummaryTemplate)
	}
	if st.Recording {
		u.recording = true
		u.busy = false
		u.status.SetLabel("Recording")
		u.elapsed.SetLabel(formatClock(st.ElapsedMs))
		u.elapsed.SetVisible(true)
		u.toggleButton.SetLabel("Stop recording")
		u.toggleButton.RemoveCssClass("suggested-action")
		u.toggleButton.AddCssClass("destructive-action")
		u.toggleButton.SetSensitive(true)
		u.setProgressVisible(false)
	} else if st.Busy {
		u.recording = false
		u.busy = true
		u.toggleButton.SetSensitive(false)
		u.status.SetLabel("Working")
		u.setProgressVisible(true)
		u.setProgress(st.Progress, st.Message)
		u.elapsed.SetVisible(false)
	} else {
		if u.recording || u.busy || u.hasError {
			u.setIdle()
		}
		u.recording = false
		u.busy = false
	}
	if st.Error != "" && st.Error != u.lastError {
		u.showError(st.Error)
	}
	u.lastError = st.Error
	if u.sessionNameEntry != nil {
		u.sessionNameEntry.SetSensitive(!st.Recording && !st.Busy)
		if wasRecording && !st.Recording {
			u.sessionNameEntry.SetText("")
		}
	}
	if st.Mic.Name != "" {
		u.setDeviceStatus(originMic, st.Mic)
	}
	if st.System.Name != "" {
		u.setDeviceStatus(originSystem, st.System)
	}
}

func (u *ui) showDefaultDevices() {
	mic, sink, err := resolveDefaults(u.ctx)
	if err != nil {
		return
	}
	u.setDevice(originMic, mic)
	u.setDevice(originSystem, sink)
}

func (u *ui) setDevice(origin string, dev audioDevice) {
	text := prettyDeviceName(dev.Name)
	if deviceMuted(u.ctx, dev) {
		text += " (muted)"
	}
	u.idle(func() { u.setDeviceText(origin, dev.Name, text) })
}

func (u *ui) setDeviceStatus(origin string, st DeviceStatus) {
	text := prettyDeviceName(st.Name)
	if st.Muted {
		text += " (muted)"
	}
	u.setDeviceText(origin, st.Name, text)
}

func (u *ui) setDeviceText(origin, name, text string) {
	label := u.micLabel
	if origin == originSystem {
		label = u.systemLabel
	}
	if label.GetLabel() == text {
		return
	}
	label.SetLabel(text)
	label.SetTooltipText(name)
}

func (u *ui) setIdle() {
	u.recording = false
	u.busy = false
	u.status.SetLabel("Idle")
	u.hasError = false
	u.elapsed.SetVisible(false)
	u.toggleButton.SetLabel("Start recording")
	u.toggleButton.RemoveCssClass("destructive-action")
	u.toggleButton.AddCssClass("suggested-action")
	u.toggleButton.SetSensitive(true)
	u.setProgressVisible(false)
}

func (u *ui) setProgress(frac float64, msg string) {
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
	summaries, err := loadSessions(u.sessionsDir)
	if err != nil {
		return
	}
	if sameSummaries(u.rows, summaries) {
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
		selected := s
		u.selected = &selected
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
	u.renderedBody = ""
	u.renderedSummary = ""
	u.releaseMedia()
	u.title.SetLabel("Select a session")
	u.title.SetTooltipText("")
	u.modelLabel.SetLabel("")
	u.buffer.SetText("", -1)
	if u.summaryBuf != nil {
		u.summaryBuf.SetText("", -1)
	}
	u.actionsMenu.SetVisible(false)
	u.renameSessionBtn.SetVisible(false)
	u.retry.SetVisible(false)
	u.summarize.SetVisible(false)
	u.reveal.SetVisible(false)
	u.delete.SetVisible(false)
}

func (u *ui) confirmDelete(s sessionSummary) {
	label := s.Name
	if label == "" {
		label = s.StartedAt.Format("2006-01-02 15:04")
	}
	dialog := adw.NewMessageDialog(&u.win.Window,
		"Delete session?",
		"The audio and transcript from "+label+" will be removed. This cannot be undone.")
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
			u.releaseMedia()
		}
		if err := u.client.Delete(s.Dir); err != nil {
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
	label := s.Name
	if label == "" {
		label = s.StartedAt.Format("Mon 15:04")
	}
	when := gtk.NewLabel(label)
	when.AddCssClass("caption-heading")
	when.SetXalign(0)
	when.SetHexpand(true)
	when.SetEllipsize(pango.EllipsizeEndValue)
	when.SetTooltipText(s.StartedAt.Local().Format("2006-01-02 15:04"))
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
		if s.SummaryError != "" {
			return formatDuration(s.DurationMs) + ", summary failed"
		}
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
	u.renderedBody = ""
	u.renderedSummary = ""
	u.showDetail(s)
}

// showDetail fills the right pane for a session. It is called both when the
// selection changes and when the list refreshes, so it must not disturb
// playback or re-render the same text twice.
func (u *ui) showDetail(s sessionSummary) {
	sessionLabel := s.Name
	if sessionLabel == "" {
		sessionLabel = s.StartedAt.Format("2006-01-02 15:04")
	}
	u.title.SetLabel(sessionLabel)
	u.title.SetTooltipText(s.StartedAt.Local().Format("2006-01-02 15:04"))
	u.modelLabel.SetLabel(sessionModelLabel(s.Model))
	u.actionsMenu.SetVisible(true)
	u.renameSessionBtn.SetVisible(true)
	u.reveal.SetVisible(true)
	u.retry.SetVisible(s.HasAudio)
	u.retry.SetSensitive(true)
	if s.Status == statusDone && s.HasText {
		u.retry.SetLabel("Re-transcribe")
		u.retry.SetTooltipText("Run transcription again with another model")
	} else {
		u.retry.SetLabel("Transcribe")
		u.retry.SetTooltipText("Transcribe this session")
	}

	u.summarize.SetVisible(s.HasAudio)
	switch {
	case !u.summaryReady:
		u.summarize.SetSensitive(false)
		u.summarize.SetTooltipText("Configure a summary endpoint in Settings first")
	case !s.HasText:
		u.summarize.SetSensitive(false)
		u.summarize.SetTooltipText("Transcribe this session first")
	default:
		u.summarize.SetSensitive(true)
		u.summarize.SetTooltipText("Create a summary from the transcript")
	}
	label := "Summarize"
	if s.HasSummary {
		label = "New summary"
	}
	if u.summarize.GetLabel() != label {
		u.summarize.SetLabel(label)
	}

	u.delete.SetVisible(true)
	if ok, why, err := u.client.CanDelete(s.Dir); err != nil {
		u.delete.SetSensitive(true)
		u.delete.SetTooltipText("Delete this session")
	} else if ok {
		u.delete.SetSensitive(true)
		u.delete.SetTooltipText("Delete this session")
	} else {
		u.delete.SetSensitive(false)
		u.delete.SetTooltipText(why)
	}

	mix := filepath.Join(s.Dir, "mix.opus")
	if s.HasAudio && fileExists(mix) {
		if u.mediaDir != s.Dir {
			u.setupMedia(mix, s.Dir)
		}
		u.controls.SetVisible(true)
	} else {
		u.releaseMedia()
	}

	body := ""
	markup := false
	var tf *transcriptFile
	if t, err := readTranscript(filepath.Join(s.Dir, "transcript.json")); err == nil {
		tf = &t
		body = renderTranscriptMarkup(t)
		markup = true
	} else if data, err := os.ReadFile(filepath.Join(s.Dir, "transcript.md")); err == nil {
		body = string(data)
	} else if s.Error != "" {
		body = s.Error
	} else {
		body = "No transcript yet."
	}

	// Replacing the buffer resets the scroll position, so only do it when the
	// session or its text actually changed. Refreshing the session list every
	// few seconds must not disturb someone reading a transcript.
	if u.renderedID != s.Dir || u.renderedBody != body {
		u.renderedID = s.Dir
		u.renderedBody = body
		u.renderSpeakerChips(s.Dir, tf)

		if markup {
			u.buffer.SetText("", 0)
			var iter gtk.TextIter
			u.buffer.GetEndIter(&iter)
			u.buffer.InsertMarkup(&iter, body, -1)
		} else {
			u.buffer.SetText(body, -1)
		}
	}
	u.renderedSt = s.Status

	summaryBody := u.summaryPaneBody(s.Dir)
	summaryKey := s.Dir + "\x00" + summaryBody
	if u.renderedSummary != summaryKey {
		u.renderedSummary = summaryKey
		u.summaryBuf.SetText("", 0)
		var iter gtk.TextIter
		u.summaryBuf.GetEndIter(&iter)
		u.summaryBuf.InsertMarkup(&iter, summaryBody, -1)
	}
}

// summaryPaneBody renders what the Summary page shows for one session as
// Pango markup, with the model's Markdown formatted for reading.
func (u *ui) summaryPaneBody(dir string) string {
	sf, err := readSummary(dir)
	if err != nil {
		return `<span alpha="60%">No summary yet.

Choose Summarize to make one from this transcript.</span>`
	}
	var b strings.Builder
	if sf.Error != "" {
		b.WriteString(`<span foreground="#c01c28">Summary failed: `)
		b.WriteString(html.EscapeString(sf.Error))
		b.WriteString(`</span>

Fix the endpoint in Settings, then use Summarize to try again.`)
		return b.String()
	}
	name := sf.TemplateName
	if name == "" {
		name = sf.Template
	}
	fmt.Fprintf(&b, `<span alpha="60%%">%s · %s · %s</span>`+"\n",
		html.EscapeString(name),
		html.EscapeString(sf.Model),
		sf.CreatedAt.Local().Format("2006-01-02 15:04"))
	if summaryStale(dir, sf) {
		b.WriteString(`<span foreground="#9a6700">` + "\n" + `This summary was made from an earlier transcript. Use Summarize to refresh it.` + `</span>` + "\n")
	}
	for _, w := range sf.Warnings {
		b.WriteString("\n" + `<span foreground="#9a6700">` + html.EscapeString(w) + `</span>` + "\n")
	}
	b.WriteString("\n")
	b.WriteString(renderSummaryMarkup(sf.Text))
	b.WriteString("\n")
	return b.String()
}

// promptSummarize asks which template to use for the selected session.
func (u *ui) promptSummarize() {
	if u.selected == nil {
		return
	}
	s := *u.selected
	view, err := u.client.SummaryConfig()
	if err != nil {
		u.showError("could not read the summary settings: " + err.Error())
		return
	}
	if !view.Ready {
		u.showError("Configure a summary endpoint and model in Settings first.")
		return
	}
	if !s.HasText {
		u.showError("Transcribe this session before summarizing it.")
		return
	}
	if len(view.Templates) == 0 {
		u.showError("No summary templates are available.")
		return
	}

	title := "Summarize session"
	desc := "Choose a template. The transcript is sent to your endpoint."
	if s.HasSummary {
		title = "New summary"
		desc = "Choose a template. The new summary replaces the current one."
	}
	dialog := adw.NewMessageDialog(&u.win.Window, title, desc)
	dialog.AddResponse("cancel", "Cancel")
	dialog.AddResponse("run", "Summarize")
	dialog.SetResponseAppearance("run", adw.ResponseSuggestedValue)
	dialog.SetDefaultResponse("run")
	dialog.SetCloseResponse("cancel")
	dialog.SetModal(true)
	dialog.SetTransientFor(&u.win.Window)

	templateRow := adw.NewComboRow()
	templateRow.SetTitle("Template")
	labels := make([]string, 0, len(view.Templates))
	selected := 0
	current := view.Template
	if sf, err := readSummary(s.Dir); err == nil && sf.Template != "" {
		current = sf.Template
	}
	for i, t := range view.Templates {
		labels = append(labels, t.Name)
		if t.ID == current {
			selected = i
		}
	}
	list := gtk.NewStringList(labels)
	templateRow.SetModel(list)
	list.Unref()
	templateRow.SetSelected(uint32(selected))

	group := adw.NewPreferencesGroup()
	group.Add(&templateRow.Widget)

	var onResponse func(adw.MessageDialog, string)
	onResponse = func(_ adw.MessageDialog, id string) {
		dialog.Close()
		if id != "run" {
			return
		}
		idx := int(templateRow.GetSelected())
		if idx < 0 || idx >= len(view.Templates) {
			return
		}
		tpl := view.Templates[idx]
		go func() {
			if err := u.client.Summarize(s.Dir, tpl.ID); err != nil {
				u.idle(func() { u.showError(err.Error()) })
			}
		}()
	}
	dialog.ConnectResponse(&onResponse)
	dialog.SetExtraChild(&group.Widget)
	u.keep = append(u.keep, &onResponse, dialog)
	dialog.Present()
}

// renderSpeakerChips rebuilds the rename buttons for one transcript.
func (u *ui) renderSpeakerChips(dir string, tf *transcriptFile) {
	if u.speakerBox == nil {
		return
	}
	for _, btn := range u.speakerChips {
		u.speakerBox.Remove(&btn.Widget)
	}
	u.speakerChips = nil
	u.speakerKeep = nil
	if tf == nil || len(tf.Speakers) == 0 {
		u.speakerBox.SetVisible(false)
		u.speakerScroll.SetVisible(false)
		return
	}
	for _, sp := range tf.Speakers {
		sp := sp
		btn := gtk.NewButtonWithLabel(sp.Label)
		btn.AddCssClass("pill")
		btn.SetTooltipText("Rename " + sp.Label)
		var onClicked func(gtk.Button)
		onClicked = func(gtk.Button) { u.renameSpeakerDialog(dir, sp) }
		btn.ConnectClicked(&onClicked)
		u.speakerKeep = append(u.speakerKeep, &onClicked)
		u.speakerBox.Append(&btn.Widget)
		u.speakerChips = append(u.speakerChips, btn)
	}
	u.speakerBox.SetVisible(true)
	u.speakerScroll.SetVisible(true)
}

func (u *ui) promptRenameSession(s sessionSummary) {
	dialog := adw.NewMessageDialog(&u.win.Window,
		"Rename session",
		"Give this session a name. Leave it empty to use the date and time.")
	entry := gtk.NewEntry()
	entry.SetText(s.Name)
	entry.SetPlaceholderText(s.StartedAt.Local().Format("2006-01-02 15:04"))
	entry.SetMaxLength(maxSessionNameRunes)
	entry.SetActivatesDefault(true)
	dialog.SetExtraChild(&entry.Widget)
	dialog.AddResponse("cancel", "Cancel")
	dialog.AddResponse("rename", "Rename")
	dialog.SetResponseAppearance("rename", adw.ResponseSuggestedValue)
	dialog.SetDefaultResponse("rename")
	dialog.SetCloseResponse("cancel")
	dialog.SetModal(true)
	dialog.SetTransientFor(&u.win.Window)

	var onResponse func(adw.MessageDialog, string)
	onResponse = func(_ adw.MessageDialog, id string) {
		dialog.Close()
		if id != "rename" {
			return
		}
		name := entry.GetText()
		go func() {
			if err := u.client.RenameSession(s.Dir, name); err != nil {
				u.idle(func() { u.showError(err.Error()) })
				return
			}
			u.idle(func() {
				u.renderedID = ""
				u.renderedBody = ""
				u.renderedSummary = ""
				u.refreshSessions()
				if u.selected != nil {
					u.showDetail(*u.selected)
				}
			})
		}()
	}
	u.keep = append(u.keep, &onResponse, dialog, entry)
	dialog.ConnectResponse(&onResponse)
	dialog.Present()
}

func (u *ui) renameSpeakerDialog(dir string, sp speakerInfo) {
	dialog := adw.NewMessageDialog(&u.win.Window,
		"Rename speaker",
		"Choose a name for "+sp.Label+". Leave it empty to use the detected name.")
	entry := gtk.NewEntry()
	entry.SetText(sp.Label)
	entry.SetPlaceholderText(sp.Label)
	entry.SetActivatesDefault(true)
	dialog.SetExtraChild(&entry.Widget)
	dialog.AddResponse("cancel", "Cancel")
	dialog.AddResponse("rename", "Rename")
	dialog.SetResponseAppearance("rename", adw.ResponseSuggestedValue)
	dialog.SetDefaultResponse("rename")
	dialog.SetCloseResponse("cancel")
	dialog.SetModal(true)
	dialog.SetTransientFor(&u.win.Window)

	var onResponse func(adw.MessageDialog, string)
	onResponse = func(_ adw.MessageDialog, id string) {
		dialog.Close()
		if id != "rename" {
			return
		}
		label := entry.GetText()
		go func() {
			if err := u.client.RenameSpeaker(dir, sp.ID, label); err != nil {
				u.idle(func() { u.showError(err.Error()) })
				return
			}
			u.idle(func() {
				u.renderedID = ""
				u.renderedBody = ""
				if u.selected != nil {
					u.showDetail(*u.selected)
				}
			})
		}()
	}
	u.keep = append(u.keep, &onResponse, dialog, entry)
	dialog.ConnectResponse(&onResponse)
	dialog.Present()
}

func sessionModelLabel(id string) string {
	if id == "" {
		return "Model: not recorded"
	}
	if m, ok := modelByID(id); ok {
		return "Model: " + m.Name
	}
	return "Model: " + id
}

// promptRetranscribe asks which installed model to use for a session. The new
// transcript replaces the current one.
func (u *ui) promptRetranscribe() {
	if u.selected == nil {
		return
	}
	s := *u.selected
	view, err := u.client.Models()
	if err != nil {
		u.showError("could not list models: " + err.Error())
		return
	}
	var installed []modelView
	for _, m := range view.Models {
		if m.Installed {
			installed = append(installed, m)
		}
	}
	if len(installed) == 0 {
		u.showError("Download a speech model in Settings first.")
		return
	}

	title := "Re-transcribe session"
	desc := "Choose a model. The new transcript replaces the current one."
	if s.Status != statusDone || !s.HasText {
		title = "Transcribe session"
		desc = "Choose a model for this session."
	}
	if u.diarizeEnabled {
		desc += " Speaker identification will label who spoke."
	}
	dialog := adw.NewMessageDialog(&u.win.Window, title, desc)
	dialog.AddResponse("cancel", "Cancel")
	dialog.AddResponse("run", "Transcribe")
	dialog.SetResponseAppearance("run", adw.ResponseSuggestedValue)
	dialog.SetDefaultResponse("run")
	dialog.SetCloseResponse("cancel")
	dialog.SetModal(true)
	dialog.SetTransientFor(&u.win.Window)

	box := gtk.NewBox(gtk.OrientationVerticalValue, 12)
	modelRow := adw.NewComboRow()
	modelRow.SetTitle("Model")
	labels := make([]string, 0, len(installed))
	selected := 0
	activeIdx, sessionIdx := -1, -1
	for i, m := range installed {
		labels = append(labels, m.Name)
		if m.ID == view.Selected {
			activeIdx = i
		}
		if m.ID == s.Model {
			sessionIdx = i
		}
	}
	switch {
	case activeIdx >= 0:
		selected = activeIdx
	case sessionIdx >= 0:
		selected = sessionIdx
	}
	modelList := gtk.NewStringList(labels)
	modelRow.SetModel(modelList)
	modelList.Unref()
	modelRow.SetSelected(uint32(selected))

	// ComboRow only activates inside a list box, so give the dialog a
	// preferences group instead of appending the rows to a plain box.
	group := adw.NewPreferencesGroup()
	group.Add(&modelRow.Widget)

	langRow := adw.NewComboRow()
	langRow.SetTitle("Language")
	group.Add(&langRow.Widget)
	box.Append(&group.Widget)

	fillLang := func(idx int) {
		if idx < 0 || idx >= len(installed) {
			return
		}
		m := installed[idx]
		if len(m.Langs) == 0 {
			langRow.SetVisible(false)
			return
		}
		langs := make([]string, 0, len(m.Langs))
		for _, l := range m.Langs {
			langs = append(langs, l.Name)
		}
		langRow.SetVisible(true)
		lst := gtk.NewStringList(langs)
		langRow.SetModel(lst)
		lst.Unref()
		langRow.SetSelected(0)
	}
	fillLang(selected)

	var onModel func(gobject.Object, uintptr)
	onModel = func(gobject.Object, uintptr) { fillLang(int(modelRow.GetSelected())) }
	modelRow.ConnectNotify(&onModel)

	var onResponse func(adw.MessageDialog, string)
	onResponse = func(_ adw.MessageDialog, id string) {
		dialog.Close()
		if id != "run" {
			return
		}
		idx := int(modelRow.GetSelected())
		if idx < 0 || idx >= len(installed) {
			return
		}
		m := installed[idx]
		lang := ""
		if langRow.GetVisible() {
			li := int(langRow.GetSelected())
			if li >= 0 && li < len(m.Langs) {
				lang = m.Langs[li].Code
			}
		}
		go func() {
			if err := u.client.Retranscribe(s.Dir, m.ID, lang); err != nil {
				u.idle(func() { u.showError(err.Error()) })
			}
		}()
	}
	dialog.ConnectResponse(&onResponse)
	dialog.SetExtraChild(&box.Widget)
	u.keep = append(u.keep, &onModel, &onResponse, dialog)
	dialog.Present()
}

func (u *ui) present() {
	u.win.Present()
}
