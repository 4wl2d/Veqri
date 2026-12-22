package console

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
)

// Bodies of /console/api, also used by the command line.

type Opened struct {
	URL string `json:"url"`
}

type Link struct {
	Token string `json:"token"`
}

type Status struct {
	Version string     `json:"version"`
	Lang    proto.Lang `json:"lang"`
	Origin  string     `json:"origin"`
	Parts   []Part     `json:"parts"`
}

type NetworkSwitch struct {
	On bool `json:"on"`
}

type Code struct {
	Code    string    `json:"code"`
	Expires time.Time `json:"expires"`
	Origin  string    `json:"origin"`
	QR      *QR       `json:"qr,omitempty"`
}

// QR is a pairing link as an SVG path, one unit per module.
type QR struct {
	Size int    `json:"size"`
	Path string `json:"path"`
}

type Widget struct {
	Key string `json:"key"`
}

type Project struct {
	proto.Project
	Dir string `json:"dir,omitempty"`
	// Problem says why agents cannot work there now, for example because the
	// folder was moved.
	Problem string `json:"problem,omitempty"`
}

type ProjectList struct {
	Projects []Project           `json:"projects"`
	Agents   []proto.AgentStatus `json:"agents"`
}

type ProjectAdd struct {
	Dir     string   `json:"dir"`
	Name    string   `json:"name"`
	Aliases []string `json:"aliases"`
}

func (c *console) open(r *http.Request) (any, error) {
	// The code is in the fragment, which browsers keep to themselves.
	return Opened{URL: "http://" + r.Host + "/#open=" + c.entry.newCode()}, nil
}

func (c *console) link(r *http.Request) (any, error) {
	token, err := c.Devices.LinkToken(r.Context())
	return Link{Token: token}, err
}

func (c *console) status(r *http.Request) (any, error) {
	return Status{Version: core.Version, Lang: c.Settings.Get().Lang, Origin: c.Origin(), Parts: c.Parts(r.Context())}, nil
}

func (c *console) network(r *http.Request) (any, error) {
	var body NetworkSwitch
	if err := read(r, &body); err != nil {
		return nil, err
	}
	if body.On {
		return struct{}{}, c.Network.Up()
	}
	return struct{}{}, c.Network.Down()
}

func (c *console) pair(r *http.Request) (any, error) {
	code, expires, err := c.Devices.NewCode(r.Context())
	if err != nil {
		return nil, err
	}
	answer := Code{Code: code, Expires: expires, Origin: c.Origin()}
	if qr, err := newQR("veqri://pair?code=" + code + "&origin=" + answer.Origin); err == nil {
		answer.QR = &QR{Size: qr.size, Path: qr.path()}
	}
	return answer, nil
}

func (c *console) devices(r *http.Request) (any, error) { return c.Devices.Devices(r.Context()) }

func (c *console) revoke(r *http.Request) (any, error) {
	return struct{}{}, c.Devices.Revoke(r.Context(), r.PathValue("id"))
}

func (c *console) widget(r *http.Request) (any, error) {
	key, err := c.WidgetKey(r.Context())
	return Widget{Key: key}, err
}

func (c *console) newWidget(r *http.Request) (any, error) {
	if err := c.ForgetWidgetKey(r.Context()); err != nil {
		return nil, err
	}
	return c.widget(r)
}

func (c *console) projects(r *http.Request) (any, error) {
	known, err := c.Projects.List(r.Context())
	if err != nil {
		return nil, err
	}
	answer := ProjectList{Projects: make([]Project, len(known)), Agents: c.Tasks.Agents(r.Context())}
	for i, project := range known {
		answer.Projects[i] = Project{Project: project}
		dir, err := c.Projects.Dir(r.Context(), project.ID)
		if problem, ok := errors.AsType[*proto.Error](err); ok {
			answer.Projects[i].Problem = problem.Message
		} else if err != nil {
			return nil, err
		}
		answer.Projects[i].Dir = dir
	}
	return answer, nil
}

func (c *console) addProject(r *http.Request) (any, error) {
	var body ProjectAdd
	if err := read(r, &body); err != nil {
		return nil, err
	}
	aliases := []string{}
	for _, alias := range body.Aliases {
		if alias = strings.TrimSpace(alias); alias != "" {
			aliases = append(aliases, alias)
		}
	}
	return c.Projects.Add(r.Context(), strings.TrimSpace(body.Dir), strings.TrimSpace(body.Name), aliases)
}

func (c *console) removeProject(r *http.Request) (any, error) {
	return struct{}{}, c.Projects.Remove(r.Context(), r.PathValue("id"))
}

func (c *console) startTask(r *http.Request) (any, error) {
	var body proto.TaskStart
	if err := read(r, &body); err != nil {
		return nil, err
	}
	id, err := c.Tasks.Start(core.WithOrigin(r.Context(), ids.New()), body)
	return proto.TaskID{TaskID: id}, err
}

func (c *console) task(r *http.Request) (any, error) {
	return c.Tasks.Detail(r.Context(), r.PathValue("id"))
}

func (c *console) taskLog(r *http.Request) (any, error) {
	return c.TaskLog(r.Context(), r.PathValue("id"))
}
