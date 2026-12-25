package updater

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"time"

	"funpay-manager/internal/nodeapi"
)

const (
	// lastWithoutNodeUpdate — последняя версия ноды, которую нельзя обновить из панели: перейдя на неё или старше,
	// вернуться кнопкой было бы нельзя. Сам образ помощник на сервере проверяет ещё раз — по метке.
	lastWithoutNodeUpdate = "0.2.3-beta"
	maxNodeVersions       = 30
	nodeVersionsTTL       = 5 * time.Minute // у API GitHub без токена 60 запросов в час
)

// NodeVersion — опубликованная версия, на которую можно перевести ноду.
type NodeVersion struct {
	Version     string `json:"version"`
	Prerelease  bool   `json:"prerelease"`
	PublishedAt string `json:"publishedAt"`
	Relation    string `json:"relation"`   // к версии ноды: newer, current, older; пусто — версия ноды неизвестна
	AbovePanel  bool   `json:"abovePanel"` // новее этой панели: она может не суметь подключиться к такой ноде
}

type nodeRelease struct {
	version    string
	sv         semver
	prerelease bool
	published  string
}

// NodeVersions — версии ноды от новых к старым; current — установленная на сервере.
func (u *Updater) NodeVersions(ctx context.Context, current string) ([]NodeVersion, error) {
	rels, err := u.nodeReleases(ctx)
	if err != nil {
		return nil, err
	}
	cur, curOK := parseVersion(current)
	own, ownOK := parseVersion(u.Current)
	out := make([]NodeVersion, 0, len(rels))
	for _, r := range rels {
		v := NodeVersion{Version: r.version, Prerelease: r.prerelease, PublishedAt: r.published,
			AbovePanel: ownOK && compareVersions(r.sv, own) > 0}
		if curOK {
			v.Relation = [...]string{"older", "current", "newer"}[compareVersions(r.sv, cur)+1]
		}
		out = append(out, v)
	}
	return out, nil
}

func (u *Updater) nodeReleases(ctx context.Context) ([]nodeRelease, error) {
	u.mu.Lock()
	cached, at := u.nodeRels, u.nodeRelsAt
	u.mu.Unlock()
	if !at.IsZero() && time.Since(at) < nodeVersionsTTL {
		return cached, nil
	}
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	resp, err := u.get(ctx, u.apiBase+"/repos/"+Repo+"/releases?per_page=50", "application/vnd.github+json", true)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var list []ghRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAPIBody)).Decode(&list); err != nil {
		return nil, errors.New("Не удалось разобрать ответ GitHub")
	}
	min, _ := parseVersion(lastWithoutNodeUpdate)
	out := []nodeRelease{}
	for _, r := range list {
		version, tagged := strings.CutPrefix(r.TagName, "v")
		sv, ok := parseVersion(version)
		if !tagged || !ok || r.Draft || !nodeapi.ValidVersion(version) || compareVersions(sv, min) <= 0 {
			continue
		}
		out = append(out, nodeRelease{version, sv, r.Prerelease || len(sv.pre) > 0, r.PublishedAt})
	}
	slices.SortFunc(out, func(a, b nodeRelease) int { return compareVersions(b.sv, a.sv) })
	if len(out) > maxNodeVersions {
		out = out[:maxNodeVersions]
	}
	u.mu.Lock()
	u.nodeRels, u.nodeRelsAt = out, time.Now()
	u.mu.Unlock()
	return out, nil
}
