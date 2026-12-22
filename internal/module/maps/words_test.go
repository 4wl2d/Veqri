package maps

import (
	"testing"
	"time"

	"github.com/veqri/veqri/internal/proto"
)

func TestUnderstand(t *testing.T) {
	for phrase, want := range map[string]wish{
		"Аптека рядом.":                     {query: "Аптека"},
		"до вокзала":                        {query: "вокзал", heard: "вокзала"},
		"Как дойти до ближайшей аптеки?":    {query: "аптека", heard: "аптеки"},
		"маршрут до Третьяковской галереи":  {query: "Третьяковская галерея", heard: "Третьяковской галереи"},
		"до парка Горького на велосипеде":   {query: "парк Горького", heard: "парка Горького", by: bike},
		"до Большого театра пешком":         {query: "Большой театр", heard: "Большого театра", by: foot},
		"в Пятёрочку":                       {query: "Пятёрочка", heard: "Пятёрочку"},
		"поехали домой на машине":           {query: "домой", by: car},
		"на работу":                         {query: "работа", heard: "работу"},
		"до улицы Садовая, 5":               {query: "улица Садовая, 5", heard: "улицы Садовая, 5"},
		"до метро":                          {query: "метро"},
		"до музея":                          {query: "музей", heard: "музея"},
		"на велосипеде":                     {by: bike},
		"Кафе Ромашка":                      {query: "Кафе Ромашка"},
		"Ростов-на-Дону":                    {query: "Ростов-на-Дону"},
		"find the nearest pharmacy near me": {query: "pharmacy"},
		"take me to the station by car":     {query: "station", by: car},
		"?!":                                {},
	} {
		if got := understand(phrase); got != want {
			t.Errorf("understand(%q) = %+v, want %+v", phrase, got, want)
		}
	}
}

func TestCategories(t *testing.T) {
	for query, want := range map[string]string{
		"аптека": "Аптека", "аптеку": "Аптека", "продуктовый магазин": "Магазин", "кофейня": "Кафе", "банкомат": "Банкомат",
		"банк": "Банк", "парковка": "Парковка", "парк": "Парк", "метро": "Станция", "gas station": "Заправка", "bus stop": "Остановка",
		"train station": "Станция", "кафе Ромашка": "", "Курский вокзал": "", "парк Горького": "", "паркетный мир": "", "": "",
	} {
		if got, _ := categoryOf(query); got.ru != want {
			t.Errorf("categoryOf(%q) = %q, want %q", query, got.ru, want)
		}
	}
}

func TestToRemember(t *testing.T) {
	for phrase, want := range map[string]struct {
		name string
		ok   bool
	}{
		"Запомни это место как дом": {"home", true}, "запомни это как работу": {"work", true}, "remember this as home": {"home", true},
		"запомни это место": {"", true}, "домой": {"", false}, "до работы": {"", false},
	} {
		if name, ok := toRemember(phrase); name != want.name || ok != want.ok {
			t.Errorf("toRemember(%q) = %q, %v", phrase, name, ok)
		}
	}
}

func TestExactPlace(t *testing.T) {
	want := place{Name: "Аптека 5", Detail: "Садовая улица 7", At: point{-12.34567, 123.4}}
	got, ok := parseExact(want.exact())
	if !ok || got != want {
		t.Fatalf("%q came back as %+v, %v", want.exact(), got, ok)
	}
	for _, text := range []string{"Садовая улица, 5", "12, 5", "95.5,10.5 место", "10.5,200.5"} {
		if got, ok := parseExact(text); ok {
			t.Errorf("parseExact(%q) = %+v", text, got)
		}
	}
	if got, _ := parseExact("10.5,20.5"); got.Name != "10.5, 20.5" {
		t.Errorf("a place without a name is called %q", got.Name)
	}
}

func TestNumbersInWords(t *testing.T) {
	for metres, want := range map[float64]string{3: "10 м", 124: "120 м", 994: "990 м", 996: "1 км", 1240: "1,2 км", 9960: "10 км", 24400: "24 км"} {
		if got := far(proto.Russian, metres); got != want {
			t.Errorf("far(%v) = %q, want %q", metres, got, want)
		}
	}
	for d, want := range map[time.Duration]string{
		10 * time.Second: "1 мин", 59*time.Minute + 40*time.Second: "1 ч", 65 * time.Minute: "1 ч 5 мин", 14 * time.Minute: "14 мин",
	} {
		if got := lasting(proto.Russian, d); got != want {
			t.Errorf("lasting(%v) = %q, want %q", d, got, want)
		}
	}
	for want, turn := range map[string]turn{
		"Направо": {kind: "end of road", side: "right"}, "Держитесь левее": {kind: "fork", side: "slight left"},
		"На кольце 2-й съезд": {kind: "roundabout", side: "right", exit: 2}, "Развернитесь": {kind: "continue", side: "uturn"}, "Цель": {kind: "arrive", side: "left"},
	} {
		if got := turn.words(proto.Russian); got != want {
			t.Errorf("%+v = %q, want %q", turn, got, want)
		}
	}
}
