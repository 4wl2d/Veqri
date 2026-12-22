package tasks

import (
	"slices"
	"testing"

	"github.com/veqri/veqri/internal/proto"
)

func project(name string, extra ...string) proto.Project {
	return proto.Project{ID: name, Name: name, Aliases: append(extra, aliases(name)...)}
}

func shelf() []proto.Project {
	return []proto.Project{
		project("eve777"),
		project("VEQRI"),
		project("lamp"),
		project("lamp-site"),
		project("PaymentGateway"),
		project("Мой дневник"),
		project("погода"),
		project("orbit-core", "орбита"),
	}
}

func TestAliases(t *testing.T) {
	for name, want := range map[string][]string{
		"eve777":         {"eve 777", "ив 777", "эве 777"},
		"VEQRI":          {"векри"},
		"PaymentGateway": {"payment gateway", "пеймент гатевей"},
		"mobile_code2":   {"mobile code 2", "мобайл коуд 2", "мобиле коде 2"},
		"HTTPServer":     {"http server", "хтп сервер"},
		"Мой дневник":    {"moy dnevnik"},
		"погода":         {"pogoda"},
	} {
		got := aliases(name)
		for _, alias := range want {
			if !slices.Contains(got, alias) {
				t.Errorf("aliases(%q) = %q, no %q", name, got, alias)
			}
		}
	}
}

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		phrase, project, rest string
	}{
		// Russian, as a recogniser writes it.
		{"Почини падение в проекте eve777", "eve777", "Почини падение"},
		{"почини падение при запуске в проекте Ив 777 и добавь тест", "eve777", "почини падение при запуске и добавь тест"},
		{"В проекте ив семь семь семь почини падение без сети.", "eve777", "Почини падение без сети."},
		{"в ив семьсот семьдесят семь обнови версию", "eve777", "обнови версию"},
		{"в Eve 777-м обнови версию", "eve777", "обнови версию"},
		{"Eve 7 7 7, запусти тесты", "eve777", "Запусти тесты"},
		{"и в 777 запусти тесты", "eve777", "запусти тесты"},
		{"в проекте ив запусти тесты", "eve777", "запусти тесты"},
		{"Векри, проверь, что сервер стартует", "VEQRI", "Проверь, что сервер стартует"},
		{"проверь сборку в векри", "VEQRI", "проверь сборку"},
		{"проверь сборку в проекте вэкри, потом обнови описание", "VEQRI", "проверь сборку, потом обнови описание"},
		{"в проекте Веркри посмотри логи", "VEQRI", "посмотри логи"},
		{"посмотри логи в проекте веки", "VEQRI", "посмотри логи"},
		{"для проекта вегри напиши описание", "VEQRI", "напиши описание"},
		{"поменяй цвет кнопки в лэмп", "lamp", "поменяй цвет кнопки"},
		{"поменяй цвет кнопки в проекте лэмп сайт", "lamp-site", "поменяй цвет кнопки"},
		{"в пеймент гейтвее добавь повтор запроса", "PaymentGateway", "добавь повтор запроса"},
		{"в проекте пэймент гейтвэй добавь повтор запроса", "PaymentGateway", "добавь повтор запроса"},
		{"добавь страницу в моём дневнике", "Мой дневник", "добавь страницу"},
		{"в погоде показывай ветер", "погода", "показывай ветер"},
		{"для погоды нужен график", "погода", "нужен график"},
		{"в проекте погоду сделай тёмную тему", "погода", "сделай тёмную тему"},
		{"почини сборку в орбите", "orbit-core", "почини сборку"},
		{"почини сборку в орбит кор", "orbit-core", "почини сборку"},
		// English.
		{"fix the crash in eve777", "eve777", "fix the crash"},
		{"in the eve 777 project fix the crash and add a test", "eve777", "fix the crash and add a test"},
		{"for eve seven seventy seven update the readme", "eve777", "update the readme"},
		{"In my project vekri, check the build", "VEQRI", "Check the build"},
		{"add a retry to the client in payment gateway", "PaymentGateway", "add a retry to the client"},
		{"in moi dnevnik add a page", "Мой дневник", "add a page"},
		// The sentence needs the name, so it stays.
		{"перенеси разбор дат из векри", "VEQRI", "перенеси разбор дат из векри"},
		{"добавь eve777 в список поддерживаемых приложений", "eve777", "добавь eve777 в список поддерживаемых приложений"},
		{"перенеси разбор дат из векри в проект погода", "погода", "перенеси разбор дат из векри"},
		// Only the name.
		{"Проект eve777.", "eve777", ""},
	} {
		found, sure := find(shelf(), c.phrase)
		if len(found) == 0 || !sure {
			t.Errorf("%q: sure = %v, found = %+v", c.phrase, sure, found)
			continue
		}
		if got := found[0]; got.project.Name != c.project || got.without(c.phrase) != c.rest {
			t.Errorf("%q: %s, %q; want %s, %q", c.phrase, got.project.Name, got.without(c.phrase), c.project, c.rest)
		}
	}
}

func TestMatchIsNotSure(t *testing.T) {
	for _, phrase := range []string{
		"сравни векри и погоду",
		"почини сборку в проекте ламп сойт",
		"в проекте орби",
		"поменяй лампу в спальне",
		"почини сборку в проекте лэмп сайд",
	} {
		if found, sure := find(shelf(), phrase); sure || len(found) == 0 {
			t.Errorf("%q: sure = %v, found = %+v", phrase, sure, found)
		}
	}
}

func TestNoProjectNamed(t *testing.T) {
	for _, phrase := range []string{
		"", "…", "почини падение при запуске без сети и добавь тест",
		"исправь ошибку в сорок четвёртой строке", "что у меня завтра в три",
		"добавь один тест для второй проверки", "верни прежний порядок и убери лишнее",
		"rename the button and update the docs", "in the project add a dark theme",
		"сделай так, чтобы вокруг карточки был отступ", "проверь ещё раз", "открой настройки",
	} {
		if found, _ := find(shelf(), phrase); len(found) != 0 {
			t.Errorf("%q: %s %d", phrase, found[0].project.Name, found[0].score)
		}
	}
}

func TestUnusualText(t *testing.T) {
	projects := []proto.Project{project("灯"), project("٤٤"), project("lamp"), project("a"), project("4٤")}
	for _, phrase := range []string{"灯 ٤٤ 4٤4", "\xff\xfe lamp", "👓", "в проекте 灯", "Ёж", "-", "e", "es"} {
		for _, m := range first(find(projects, phrase)) {
			m.without(phrase)
		}
		titleOf(phrase, projects[0], []string{"Claude", ""})
	}
}

func first(found []mention, _ bool) []mention { return found }

func TestSimilarNames(t *testing.T) {
	projects := []proto.Project{project("app1"), project("app2"), project("app12")}
	for phrase, want := range map[string]string{
		"в проекте апп 2 обнови иконку": "app2", "в app один обнови иконку": "app1", "в апп 12 обнови иконку": "app12",
	} {
		if found, sure := find(projects, phrase); !sure || found[0].project.Name != want {
			t.Errorf("%q: sure = %v, found = %+v", phrase, sure, found)
		}
	}
	if found, sure := find(projects, "в проекте апп обнови иконку"); sure || len(found) != 3 {
		t.Errorf("three projects fit, sure = %v, found = %+v", sure, found)
	}
}

func TestTitle(t *testing.T) {
	agents := []string{"Codex", "Claude"}
	for _, c := range []struct{ text, want string }{
		{"Клод, в проекте eve777 почини падение при запуске. И добавь тест.", "Почини падение при запуске"},
		{"Кодекс почини main.go в eve777, версия 1.2", "Почини main.go, версия 1.2"},
		{"claude fix the crash in eve777!\nThen add a test", "Fix the crash"},
		{"почини падение при запуске без сети, потом обнови снимки экранов и проверь на планшете",
			"Почини падение при запуске без сети, потом обнови снимки…"},
		{"Клод", "Клод"},
		{"код в eve777 разложи по папкам", "Код разложи по папкам"},
		{"   ", ""},
	} {
		if got := titleOf(c.text, project("eve777"), agents); got != c.want {
			t.Errorf("titleOf(%q) = %q, want %q", c.text, got, c.want)
		}
	}
}
