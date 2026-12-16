package overheard

import (
	"encoding/json"
	"fmt"

	"github.com/godbus/dbus/v5"
)

var (
	daemonPath  = dbus.ObjectPath("/io/github/metruzanca/Overheard/Daemon")
	daemonIface = daemonBusName
)

// rpcServer is exported on the session bus by the daemon. Methods return
// quickly and let the App work on its own goroutines.
type rpcServer struct {
	app  *App
	quit func()
}

func (s *rpcServer) Status() (string, *dbus.Error) {
	raw, err := json.Marshal(s.app.Status())
	if err != nil {
		return "", dbus.MakeFailedError(err)
	}
	return string(raw), nil
}

func (s *rpcServer) Toggle() *dbus.Error {
	go s.app.toggle()
	return nil
}

func (s *rpcServer) Start() *dbus.Error {
	go s.app.start()
	return nil
}

func (s *rpcServer) StartWithName(name string) *dbus.Error {
	clean, err := normalizeSessionName(name)
	if err != nil {
		return dbus.MakeFailedError(err)
	}
	go s.app.startNamed(clean)
	return nil
}

func (s *rpcServer) Stop() *dbus.Error {
	go s.app.stop()
	return nil
}

func (s *rpcServer) Retry(dir string) *dbus.Error {
	if err := s.app.retry(dir); err != nil {
		return dbus.MakeFailedError(err)
	}
	return nil
}

func (s *rpcServer) Retranscribe(dir, modelID, language string) *dbus.Error {
	if err := s.app.retranscribe(dir, modelID, language); err != nil {
		return dbus.MakeFailedError(err)
	}
	return nil
}

func (s *rpcServer) Delete(dir string) *dbus.Error {
	if err := s.app.deleteSession(dir); err != nil {
		return dbus.MakeFailedError(err)
	}
	return nil
}

func (s *rpcServer) CanDelete(dir string) (bool, string, *dbus.Error) {
	ok, why := s.app.canDelete(dir)
	return ok, why, nil
}

func (s *rpcServer) Devices() (string, *dbus.Error) {
	dl, err := listDevices(s.app.ctx)
	if err != nil {
		return "", dbus.MakeFailedError(err)
	}
	raw, err := json.Marshal(dl)
	if err != nil {
		return "", dbus.MakeFailedError(err)
	}
	return string(raw), nil
}

func (s *rpcServer) Settings() (string, *dbus.Error) {
	raw, err := json.Marshal(s.app.settingsSnapshot())
	if err != nil {
		return "", dbus.MakeFailedError(err)
	}
	return string(raw), nil
}

func (s *rpcServer) SetDevices(mic, system string) *dbus.Error {
	if err := s.app.setDevices(mic, system); err != nil {
		return dbus.MakeFailedError(err)
	}
	return nil
}

func (s *rpcServer) Models() (string, *dbus.Error) {
	raw, err := json.Marshal(s.app.modelsView())
	if err != nil {
		return "", dbus.MakeFailedError(err)
	}
	return string(raw), nil
}

func (s *rpcServer) SetModel(id, language string) *dbus.Error {
	if err := s.app.setModel(id, language); err != nil {
		return dbus.MakeFailedError(err)
	}
	return nil
}

func (s *rpcServer) DownloadModel(id string) *dbus.Error {
	if err := s.app.downloadModelForUI(id); err != nil {
		return dbus.MakeFailedError(err)
	}
	return nil
}

func (s *rpcServer) DeleteModel(id string) *dbus.Error {
	if err := s.app.deleteModel(id); err != nil {
		return dbus.MakeFailedError(err)
	}
	return nil
}

func (s *rpcServer) SetDiarization(enabled bool) *dbus.Error {
	if err := s.app.setDiarization(enabled); err != nil {
		return dbus.MakeFailedError(err)
	}
	return nil
}

func (s *rpcServer) SetEchoReduction(enabled bool) *dbus.Error {
	if err := s.app.setEchoReduction(enabled); err != nil {
		return dbus.MakeFailedError(err)
	}
	return nil
}

func (s *rpcServer) RenameSession(dir, name string) *dbus.Error {
	if err := s.app.renameSession(dir, name); err != nil {
		return dbus.MakeFailedError(err)
	}
	return nil
}

func (s *rpcServer) RenameSpeaker(dir, id, label string) *dbus.Error {
	if err := s.app.renameSessionSpeaker(dir, id, label); err != nil {
		return dbus.MakeFailedError(err)
	}
	return nil
}

func (s *rpcServer) SummaryConfig() (string, *dbus.Error) {
	raw, err := json.Marshal(s.app.summaryConfigView())
	if err != nil {
		return "", dbus.MakeFailedError(err)
	}
	return string(raw), nil
}

func (s *rpcServer) SetSummaryConfig(baseURL, model, apiKey string) *dbus.Error {
	if err := s.app.setSummaryConfig(baseURL, model, apiKey); err != nil {
		return dbus.MakeFailedError(err)
	}
	return nil
}

func (s *rpcServer) SetSummaryTemplate(id string) *dbus.Error {
	if err := s.app.setSummaryTemplate(id); err != nil {
		return dbus.MakeFailedError(err)
	}
	return nil
}

func (s *rpcServer) Summarize(dir, templateID string) *dbus.Error {
	if err := s.app.summarize(dir, templateID); err != nil {
		return dbus.MakeFailedError(err)
	}
	return nil
}

func (s *rpcServer) Quit() *dbus.Error {
	// Answer the call first; shutting the recorder down can take a moment.
	go func() {
		s.app.shutdown()
		s.quit()
	}()
	return nil
}

// rpcClient talks to the daemon from the UI process.
type rpcClient struct {
	conn *dbus.Conn
	obj  dbus.BusObject
}

func connectRPC() (*rpcClient, error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("connect to session bus: %w", err)
	}
	var has bool
	if err := conn.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, daemonBusName).Store(&has); err != nil {
		conn.Close()
		return nil, err
	}
	if !has {
		conn.Close()
		return nil, fmt.Errorf("overheard daemon is not running")
	}
	return &rpcClient{conn: conn, obj: conn.Object(daemonBusName, daemonPath)}, nil
}

func (c *rpcClient) Close() {
	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
	}
}

func (c *rpcClient) Status() (Status, error) {
	var raw string
	if err := c.obj.Call(daemonIface+".Status", 0).Store(&raw); err != nil {
		return Status{}, err
	}
	var st Status
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return Status{}, err
	}
	return st, nil
}

func (c *rpcClient) Toggle() error {
	return c.obj.Call(daemonIface+".Toggle", 0).Err
}

func (c *rpcClient) Start() error {
	return c.obj.Call(daemonIface+".Start", 0).Err
}

func (c *rpcClient) StartWithName(name string) error {
	return c.obj.Call(daemonIface+".StartWithName", 0, name).Err
}

func (c *rpcClient) Stop() error {
	return c.obj.Call(daemonIface+".Stop", 0).Err
}

func (c *rpcClient) Retry(dir string) error {
	return c.obj.Call(daemonIface+".Retry", 0, dir).Err
}

func (c *rpcClient) Retranscribe(dir, modelID, language string) error {
	return c.obj.Call(daemonIface+".Retranscribe", 0, dir, modelID, language).Err
}

func (c *rpcClient) Delete(dir string) error {
	return c.obj.Call(daemonIface+".Delete", 0, dir).Err
}

func (c *rpcClient) CanDelete(dir string) (bool, string, error) {
	var ok bool
	var why string
	if err := c.obj.Call(daemonIface+".CanDelete", 0, dir).Store(&ok, &why); err != nil {
		return false, "", err
	}
	return ok, why, nil
}

func (c *rpcClient) Devices() (deviceList, error) {
	var raw string
	if err := c.obj.Call(daemonIface+".Devices", 0).Store(&raw); err != nil {
		return deviceList{}, err
	}
	var dl deviceList
	if err := json.Unmarshal([]byte(raw), &dl); err != nil {
		return deviceList{}, err
	}
	return dl, nil
}

func (c *rpcClient) Settings() (settings, error) {
	var raw string
	if err := c.obj.Call(daemonIface+".Settings", 0).Store(&raw); err != nil {
		return settings{}, err
	}
	var s settings
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return settings{}, err
	}
	return s, nil
}

func (c *rpcClient) SetDevices(mic, system string) error {
	return c.obj.Call(daemonIface+".SetDevices", 0, mic, system).Err
}

func (c *rpcClient) Models() (modelsView, error) {
	var raw string
	if err := c.obj.Call(daemonIface+".Models", 0).Store(&raw); err != nil {
		return modelsView{}, err
	}
	var view modelsView
	if err := json.Unmarshal([]byte(raw), &view); err != nil {
		return modelsView{}, err
	}
	return view, nil
}

func (c *rpcClient) SetModel(id, language string) error {
	return c.obj.Call(daemonIface+".SetModel", 0, id, language).Err
}

func (c *rpcClient) DownloadModel(id string) error {
	return c.obj.Call(daemonIface+".DownloadModel", 0, id).Err
}

func (c *rpcClient) DeleteModel(id string) error {
	return c.obj.Call(daemonIface+".DeleteModel", 0, id).Err
}

func (c *rpcClient) SetDiarization(enabled bool) error {
	return c.obj.Call(daemonIface+".SetDiarization", 0, enabled).Err
}

func (c *rpcClient) SetEchoReduction(enabled bool) error {
	return c.obj.Call(daemonIface+".SetEchoReduction", 0, enabled).Err
}

func (c *rpcClient) RenameSession(dir, name string) error {
	return c.obj.Call(daemonIface+".RenameSession", 0, dir, name).Err
}

func (c *rpcClient) RenameSpeaker(dir, id, label string) error {
	return c.obj.Call(daemonIface+".RenameSpeaker", 0, dir, id, label).Err
}

func (c *rpcClient) SummaryConfig() (summaryConfigView, error) {
	var raw string
	if err := c.obj.Call(daemonIface+".SummaryConfig", 0).Store(&raw); err != nil {
		return summaryConfigView{}, err
	}
	var view summaryConfigView
	if err := json.Unmarshal([]byte(raw), &view); err != nil {
		return summaryConfigView{}, err
	}
	return view, nil
}

func (c *rpcClient) SetSummaryConfig(baseURL, model, apiKey string) error {
	return c.obj.Call(daemonIface+".SetSummaryConfig", 0, baseURL, model, apiKey).Err
}

func (c *rpcClient) SetSummaryTemplate(id string) error {
	return c.obj.Call(daemonIface+".SetSummaryTemplate", 0, id).Err
}

func (c *rpcClient) Summarize(dir, templateID string) error {
	return c.obj.Call(daemonIface+".Summarize", 0, dir, templateID).Err
}

func (c *rpcClient) Quit() error {
	return c.obj.Call(daemonIface+".Quit", 0).Err
}
