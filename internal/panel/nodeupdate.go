package panel

import (
	"context"
	"errors"
	"strings"

	"funpay-manager/internal/nodeapi"
)

// NodeUpdateStatus — можно ли обновить ноду из панели и как идёт обновление.
func (p *Panel) NodeUpdateStatus(ctx context.Context, serverID string) (nodeapi.UpdateStatus, error) {
	s, err := p.need()
	if err != nil {
		return nodeapi.UpdateStatus{}, err
	}
	c, err := p.serverConn(s, serverID)
	if err != nil {
		return nodeapi.UpdateStatus{}, err
	}
	var st nodeapi.UpdateStatus
	if err := c.call(ctx, nodeapi.MNodeUpdateStatus, nil, &st); err != nil {
		var ae *appError
		if errors.As(err, &ae) && strings.HasPrefix(ae.msg, nodeapi.UnknownMethodText) {
			return nodeapi.UpdateStatus{Current: c.info().Version, State: nodeapi.UpdateIdle,
				Reason: "Эта версия ноды ещё не умеет обновляться из панели"}, nil
		}
		return nodeapi.UpdateStatus{}, wrapRemote(err, nil)
	}
	// Тексты присылает нода: ограничиваем и чистим, как и остальные её ответы.
	for _, f := range []*string{&st.Reason, &st.Error} {
		*f = truncate(sanitize(*f), maxAppErrRunes)
	}
	for _, f := range []*string{&st.Current, &st.State, &st.Step, &st.Version, &st.From} {
		*f = truncate(sanitize(*f), 64)
	}
	// По этим значениям интерфейс выбирает тексты: незнакомые до него не доходят.
	switch st.State {
	case nodeapi.UpdateWaiting, nodeapi.UpdateRunning, nodeapi.UpdateDone, nodeapi.UpdateFailed:
	default:
		st.State = nodeapi.UpdateIdle
	}
	switch st.Step {
	case "pull", "backup", "start", "rollback":
	default:
		st.Step = ""
	}
	return st, nil
}

// StartNodeUpdate просит ноду перейти на версию version. Ход показывает NodeUpdateStatus.
func (p *Panel) StartNodeUpdate(ctx context.Context, serverID, version string) error {
	if _, err := p.need(); err != nil {
		return err
	}
	if !nodeapi.ValidVersion(version) {
		return errors.New("Некорректный номер версии")
	}
	return p.callServer(ctx, serverID, nodeapi.MNodeUpdate, nodeapi.UpdateParams{Version: version}, nil)
}

// Server — сервер по ID.
func (p *Panel) Server(id string) (ServerInfo, error) {
	list, err := p.ListServers()
	if err != nil {
		return ServerInfo{}, err
	}
	for _, s := range list {
		if s.ID == id {
			return s, nil
		}
	}
	return ServerInfo{}, errNoServer
}
