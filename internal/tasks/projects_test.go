package tasks

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/veqri/veqri/internal/proto"
)

func TestFoldersThatCannotBeProjects(t *testing.T) {
	inRig(t, func(r *rig) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		for _, dir := range []string{"work/lamp", ".veqri/models", ".ssh", "Library/Caches"} {
			if err := os.MkdirAll(filepath.Join(home, dir), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		file := filepath.Join(home, "work", "list.txt")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		for link, target := range map[string]string{"keys": "../.ssh", "all": ".", "top": "/", "lost": "nowhere"} {
			if err := os.Symlink(target, filepath.Join(home, "work", link)); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(home, filepath.Join(home, "work", "me")); err != nil {
			t.Fatal(err)
		}
		for dir, want := range map[string]proto.Code{
			"":                   proto.BadRequest,
			"work/lamp":          proto.BadRequest,
			file:                 proto.BadRequest,
			home + "/work/nope":  proto.NotFound,
			home + "/work/lost":  proto.NotFound,
			"~":                  proto.Denied,
			home:                 proto.Denied,
			home + "/work/me":    proto.Denied,
			filepath.Dir(home):   proto.Denied,
			"/":                  proto.Denied,
			home + "/work/top":   proto.Denied,
			"/usr/bin":           proto.Denied,
			"/etc":               proto.Denied,
			"~/.veqri":           proto.Denied,
			"~/.veqri/models":    proto.Denied,
			"~/work/../.ssh":     proto.Denied,
			home + "/work/keys":  proto.Denied,
			"~/Library/Caches":   proto.Denied,
			"~someone/work/lamp": proto.BadRequest,
		} {
			if project, err := r.projects.Add(r.ctx, dir, "", nil); code(err) != want {
				t.Errorf("%q: %+v, %v; want %s", dir, project, err, want)
			}
		}
		if projects, _ := r.projects.List(r.ctx); len(projects) != 2 {
			t.Fatalf("projects = %+v", projects)
		}
	})
}

func TestProjects(t *testing.T) {
	inRig(t, func(r *rig) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		real := filepath.Join(home, "code", "night-lamp")
		if err := os.MkdirAll(real, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, filepath.Join(home, "link")); err != nil {
			t.Fatal(err)
		}
		project, err := r.projects.Add(r.ctx, "~/link", "", []string{" ночник ", "НОЧНИК", ""})
		if err != nil {
			t.Fatal(err)
		}
		if project.Name != "night-lamp" || project.LastUsed != nil ||
			!slices.Equal(project.Aliases, []string{"ночник", "night lamp", "найт ламп", "нигхт ламп"}) {
			t.Fatalf("project = %+v", project)
		}
		dir, err := r.projects.Dir(r.ctx, project.ID)
		if want, _ := filepath.EvalSymlinks(real); err != nil || dir != want {
			t.Fatalf("dir = %q, %v; want %q", dir, err, want)
		}
		found, rest, sure, err := r.projects.Match(r.ctx, "в ночнике добавь таймер")
		if err != nil || !sure || found[0].ID != project.ID || rest != "добавь таймер" {
			t.Fatalf("found = %+v, %q, %v, %v", found, rest, sure, err)
		}
		if found, rest, sure, err := r.projects.Match(r.ctx, "сравни ночник и orbit"); len(found) != 2 || rest != "сравни ночник и orbit" || sure || err != nil {
			t.Fatalf("found = %+v, %q, %v, %v", found, rest, sure, err)
		}
		if found, rest, sure, err := r.projects.Match(r.ctx, "что нового"); len(found) != 0 || rest != "что нового" || sure || err != nil {
			t.Fatalf("found = %+v, %q, %v, %v", found, rest, sure, err)
		}

		// The same folder again is the same project, whatever its path looks like.
		again, err := r.projects.Add(r.ctx, real, "Ночник", nil)
		if err != nil || again.ID != project.ID || again.Name != "Ночник" || !slices.Equal(again.Aliases, []string{"nochnik"}) {
			t.Fatalf("again = %+v, %v", again, err)
		}
		if _, err := r.projects.Add(r.ctx, real, "LAMP", nil); code(err) != proto.Conflict {
			t.Fatalf("a taken name: %v", err)
		}
		if _, err := r.projects.Add(r.ctx, real, strings.Repeat("я", nameLength+1), nil); code(err) != proto.BadRequest {
			t.Fatalf("a long name: %v", err)
		}

		id := r.begin(proto.Codex, again, "добавь таймер")
		if projects, _ := r.projects.List(r.ctx); projects[0].ID != project.ID || projects[0].LastUsed == nil {
			t.Fatalf("projects = %+v", projects)
		}
		if err := r.projects.Remove(r.ctx, project.ID); code(err) != proto.Busy {
			t.Fatalf("remove while an agent works: %v", err)
		}
		if err := r.Cancel(r.ctx, id); err != nil {
			t.Fatal(err)
		}
		r.want(r.begin(proto.Codex, r.orbit, "подожди"), proto.TaskRunning)
		r.want(id, proto.TaskCancelled)
		if err := r.projects.Remove(r.ctx, project.ID); err != nil {
			t.Fatal(err)
		}
		if err := r.projects.Remove(r.ctx, project.ID); code(err) != proto.NotFound {
			t.Fatalf("remove twice: %v", err)
		}
		if d := r.want(id, proto.TaskCancelled); d.Project != "Ночник" {
			t.Fatalf("detail = %+v", d)
		}
		if err := r.Follow(r.ctx, proto.TaskFollow{TaskID: id, Text: "ещё"}); code(err) != proto.NotFound {
			t.Fatalf("follow without a project: %v", err)
		}
		if back, err := r.projects.Add(r.ctx, real, "", nil); err != nil || back.ID != project.ID {
			t.Fatalf("back = %+v, %v", back, err)
		}

		if err := os.RemoveAll(real); err != nil {
			t.Fatal(err)
		}
		if _, err := r.projects.Dir(r.ctx, project.ID); code(err) != proto.NotFound {
			t.Fatalf("a folder that is gone: %v", err)
		}
		if err := os.Symlink(filepath.Join(home, ".."), real); err != nil {
			t.Fatal(err)
		}
		if _, err := r.projects.Dir(r.ctx, project.ID); err == nil {
			t.Fatal("the folder was replaced by a link and is still trusted")
		}
	})
}
