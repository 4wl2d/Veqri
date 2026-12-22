package tasks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

// Projects is the list of folders in which agents may work.
type Projects struct {
	store    *store.Store
	bus      core.Bus
	settings core.Settings
}

func (p *Projects) say(ru, en string) string { return core.Text(p.settings.Get().Lang, ru, en) }

func (p *Projects) fail(code proto.Code, ru, en string) error {
	return proto.Fail(code, p.say(ru, en))
}

// List returns the projects, the one used last first.
func (p *Projects) List(ctx context.Context) ([]proto.Project, error) {
	return listProjects(ctx, p.store.DB(), "removed_at IS NULL")
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func listProjects(ctx context.Context, db querier, where string, args ...any) ([]proto.Project, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, name, aliases, used_at FROM projects
WHERE `+where+` ORDER BY used_at DESC NULLS LAST, name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	projects := []proto.Project{}
	for rows.Next() {
		var project proto.Project
		var own string
		var used sql.NullInt64
		if err := rows.Scan(&project.ID, &project.Name, &own, &used); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(own), &project.Aliases); err != nil {
			return nil, err
		}
		project.Aliases = withAliases(project.Name, project.Aliases)
		project.LastUsed = store.NullTime(used)
		projects = append(projects, project)
	}
	return projects, rows.Err()
}

// withAliases adds the ways a name is said to those the owner gave.
func withAliases(name string, own []string) []string {
	all := slices.Clone(own)
	for _, alias := range aliases(name) {
		if !slices.ContainsFunc(all, func(have string) bool { return strings.EqualFold(have, alias) }) {
			all = append(all, alias)
		}
	}
	if all == nil {
		all = []string{}
	}
	return all
}

// Match implements core.Projects. rest is the whole phrase when no project is
// clearly meant, and when the sentence needs the name: "add lamp to the list".
func (p *Projects) Match(ctx context.Context, spoken string) (found []proto.Project, rest string, sure bool, err error) {
	projects, err := p.List(ctx)
	if err != nil {
		return nil, spoken, false, err
	}
	mentions, sure := find(projects, spoken)
	for _, m := range mentions {
		found = append(found, m.project)
	}
	if sure {
		spoken = mentions[0].without(spoken)
	}
	return found, spoken, sure, nil
}

const (
	nameLength = 60
	mostNames  = 20
)

// Add allows agents to work in dir. Adding a folder again changes its name and
// aliases. An empty name is the folder's own.
func (p *Projects) Add(ctx context.Context, dir, name string, own []string) (proto.Project, error) {
	dir, err := p.folder(dir)
	if err != nil {
		return proto.Project{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = filepath.Base(dir)
	}
	names := []string{}
	for _, alias := range append([]string{name}, own...) {
		alias = strings.TrimSpace(alias)
		if utf8.RuneCountInString(alias) > nameLength || len(names) > mostNames {
			return proto.Project{}, p.fail(proto.BadRequest,
				"Слишком длинное имя или слишком много имён.", "The name is too long, or there are too many.")
		}
		if alias != "" && !slices.ContainsFunc(names, func(have string) bool { return strings.EqualFold(have, alias) }) {
			names = append(names, alias)
		}
	}
	encoded, err := json.Marshal(names[1:])
	if err != nil {
		return proto.Project{}, err
	}

	var added []proto.Project
	err = p.store.Tx(ctx, func(tx *sql.Tx) error {
		id, err := sameFolder(ctx, tx, dir)
		if err != nil {
			return err
		}
		if id == "" {
			id = ids.New()
		}
		others, err := listProjects(ctx, tx, "removed_at IS NULL AND id <> ?", id)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(others, func(other proto.Project) bool { return strings.EqualFold(other.Name, name) }) {
			return p.fail(proto.Conflict, "Проект с таким именем уже есть. Дайте другое имя.",
				"A project with this name exists. Choose another name.")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO projects(id, name, dir, aliases, created_at) VALUES (?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET name = excluded.name, dir = excluded.dir, aliases = excluded.aliases, removed_at = NULL`,
			id, name, dir, string(encoded), store.Millis(time.Now())); err != nil {
			return err
		}
		added, err = listProjects(ctx, tx, "id = ?", id)
		return err
	})
	if err != nil {
		return proto.Project{}, err
	}
	p.bus.Changed("projects")
	return added[0], nil
}

// sameFolder finds the project of a folder, also when its path is written with
// other letter case. It looks at removed projects too, to keep their tasks.
func sameFolder(ctx context.Context, tx *sql.Tx, dir string) (string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT id, dir FROM projects")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	info, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	found := ""
	for rows.Next() {
		var id, known string
		if err := rows.Scan(&id, &known); err != nil {
			return "", err
		}
		if known == dir {
			return id, nil
		}
		if other, err := os.Stat(known); err == nil && os.SameFile(info, other) {
			found = id
		}
	}
	return found, rows.Err()
}

// Remove takes a project off the list. Its tasks stay readable.
func (p *Projects) Remove(ctx context.Context, id string) error {
	err := p.store.Tx(ctx, func(tx *sql.Tx) error {
		var busy bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM tasks WHERE project_id = ? AND "+active+")", id).Scan(&busy); err != nil {
			return err
		}
		if busy {
			return p.fail(proto.Busy, "В проекте идёт работа. Остановите её и попробуйте снова.",
				"An agent works in this project. Stop it and try again.")
		}
		result, err := tx.ExecContext(ctx, "UPDATE projects SET removed_at = ? WHERE id = ? AND removed_at IS NULL", store.Millis(time.Now()), id)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err == nil && n == 0 {
			err = p.unknown()
		}
		return err
	})
	if err != nil {
		return err
	}
	p.bus.Changed("projects")
	return nil
}

func (p *Projects) unknown() error {
	return p.fail(proto.NotFound, "Такого проекта нет в списке.", "There is no such project on the list.")
}

// Dir returns the project's folder after checking that it is still the same one.
func (p *Projects) Dir(ctx context.Context, id string) (string, error) {
	var dir string
	err := p.store.DB().QueryRowContext(ctx, "SELECT dir FROM projects WHERE id = ? AND removed_at IS NULL", id).Scan(&dir)
	if errors.Is(err, sql.ErrNoRows) {
		return "", p.unknown()
	}
	if err != nil {
		return "", err
	}
	if now, err := p.folder(dir); err != nil {
		return "", err
	} else if now != dir {
		return "", p.fail(proto.Unavailable, "Папка проекта переехала. Добавьте проект снова.",
			"The project folder has moved. Add the project again.")
	}
	return dir, nil
}

// Folders in which an agent must never work freely: the system, and the places
// where the home folder keeps keys and the settings of agents.
var (
	systemFolders = []string{
		"/System", "/Library", "/Applications", "/bin", "/sbin", "/usr", "/etc", "/dev", "/private/etc",
		"/private/var/db", "/private/var/root", "/boot", "/proc", "/sys", "/root",
	}
	privateFolders = []string{".veqri", ".ssh", ".gnupg", ".aws", ".config", ".codex", ".claude", "Library"}
)

// folder returns the real path of dir, or why it cannot be a project.
func (p *Projects) folder(dir string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if rest, ok := strings.CutPrefix(dir, "~"); ok && (rest == "" || rest[0] == '/') {
		dir = home + rest
	}
	if !filepath.IsAbs(dir) {
		return "", p.fail(proto.BadRequest, "Нужен полный путь к папке.", "A full path to the folder is needed.")
	}
	real, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, fs.ErrPermission) {
		return "", p.fail(proto.Denied, "Нет доступа к этой папке.", "This folder cannot be read.")
	}
	if err != nil {
		return "", p.fail(proto.NotFound, "Такой папки нет: "+dir, "There is no such folder: "+dir)
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", p.fail(proto.BadRequest, "Это файл, а нужна папка.", "This is a file, a folder is needed.")
	}
	if holds(real, home) || filepath.Dir(real) == string(filepath.Separator) {
		return "", p.fail(proto.Denied, "Эта папка слишком большая для проекта. Выберите папку внутри неё.",
			"This folder is too wide for a project. Choose one inside it.")
	}
	forbidden := slices.Clone(systemFolders)
	for _, name := range privateFolders {
		forbidden = append(forbidden, filepath.Join(home, name))
	}
	if slices.ContainsFunc(forbidden, func(folder string) bool { return holds(folder, real) || holds(real, folder) }) {
		return "", p.fail(proto.Denied, "Это служебная папка, агенту там работать нельзя.",
			"This is a system folder, an agent may not work there.")
	}
	return real, nil
}

// holds reports whether inner is folder or lies in it. It compares files, not
// names: a Mac takes ~/Library and ~/library for the same folder.
func holds(folder, inner string) bool {
	want, err := os.Stat(folder)
	if err != nil {
		return false
	}
	for {
		if info, err := os.Stat(inner); err == nil && os.SameFile(want, info) {
			return true
		}
		up := filepath.Dir(inner)
		if up == inner {
			return false
		}
		inner = up
	}
}
