package maps

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/veqri/veqri/internal/proto"
)

type place struct {
	Name   string `json:"name"`
	Detail string `json:"detail,omitempty"` // street and house, or the city
	At     point  `json:"at"`
}

func (p place) title() string {
	if p.Detail == "" {
		return p.Name
	}
	return p.Name + " · " + p.Detail
}

// exact names this very place in a path or for a tool, also after a restart.
func (p place) exact() string {
	return strings.TrimSpace(fmt.Sprintf("%.5f,%.5f %s", p.At.Lat, p.At.Lon, p.title()))
}

var exactPlace = regexp.MustCompile(`^(-?\d{1,2}\.\d+),(-?\d{1,3}\.\d+)(?: (.*))?$`)

func parseExact(text string) (place, bool) {
	match := exactPlace.FindStringSubmatch(text)
	if match == nil {
		return place{}, false
	}
	lat, _ := strconv.ParseFloat(match[1], 64)
	lon, _ := strconv.ParseFloat(match[2], 64)
	if math.Abs(lat) > 90 || math.Abs(lon) > 180 {
		return place{}, false
	}
	name, detail, _ := strings.Cut(match[3], " · ")
	return place{Name: cmp.Or(name, match[1]+", "+match[2]), Detail: detail, At: point{lat, lon}}, true
}

// category is a kind of place that is searched by its tag: by name "аптека"
// would only find what has that word on its sign.
type category struct {
	ru, en string
	stems  []string
	tags   []string
	// named looks for the word itself among the tagged places. The tag alone
	// also marks every metro station.
	named bool
}

var categories = []category{
	{ru: "Аптека", en: "Pharmacy", stems: []string{"аптек", "pharmac", "drugstore"}, tags: []string{"amenity:pharmacy"}},
	{ru: "Кафе", en: "Café", stems: []string{"кафе", "кофе", "cafe", "café", "coffee"}, tags: []string{"amenity:cafe"}},
	{ru: "Ресторан", en: "Restaurant", stems: []string{"ресторан", "поесть", "пообедать", "поужинать", "restaurant"}, tags: []string{"amenity:restaurant"}},
	{ru: "Магазин", en: "Shop", stems: []string{"магазин", "продукт", "супермаркет", "shop", "store", "supermarket", "grocer"}, tags: []string{"shop:supermarket", "shop:convenience"}},
	{ru: "Банкомат", en: "ATM", stems: []string{"банкомат", "atm", "cash"}, tags: []string{"amenity:atm"}},
	{ru: "Банк", en: "Bank", stems: []string{"банк", "bank"}, tags: []string{"amenity:bank"}},
	{ru: "Станция", en: "Station", stems: []string{"метро", "станци", "metro", "subway", "underground", "train", "railway", "station"}, tags: []string{"railway:station"}},
	{ru: "Вокзал", en: "Railway station", stems: []string{"вокзал"}, tags: []string{"building:train_station"}, named: true},
	{ru: "Остановка", en: "Bus stop", stems: []string{"остановк", "автобус", "bus", "stop", "station"}, tags: []string{"highway:bus_stop"}},
	{ru: "Заправка", en: "Petrol station", stems: []string{"заправк", "азс", "бензин", "petrol", "gas", "fuel", "station"}, tags: []string{"amenity:fuel"}},
	{ru: "Парковка", en: "Parking", stems: []string{"парковк", "стоянк", "parking"}, tags: []string{"amenity:parking"}},
	{ru: "Больница", en: "Hospital", stems: []string{"больниц", "травмпункт", "hospital"}, tags: []string{"amenity:hospital"}},
	{ru: "Туалет", en: "Toilet", stems: []string{"туалет", "toilet", "restroom", "wc"}, tags: []string{"amenity:toilets"}},
	{ru: "Гостиница", en: "Hotel", stems: []string{"гостиниц", "отел", "hotel"}, tags: []string{"tourism:hotel"}},
	{ru: "Почта", en: "Post office", stems: []string{"почт", "post", "office"}, tags: []string{"amenity:post_office"}},
	{ru: "Пекарня", en: "Bakery", stems: []string{"пекарн", "булочн", "baker"}, tags: []string{"shop:bakery"}},
	{ru: "Парк", en: "Park", stems: []string{"парк", "park"}, tags: []string{"leisure:park"}},
}

// categoryOf knows a phrase when every word of it belongs to one kind, so
// "продуктовый магазин" is a kind and "кафе Ромашка" is a name.
func categoryOf(query string) (category, bool) {
	words := strings.Fields(strings.ToLower(query))
	if len(words) == 0 {
		return category{}, false
	}
	for _, c := range categories {
		if !slices.ContainsFunc(words, func(word string) bool {
			return !slices.ContainsFunc(c.stems, func(stem string) bool {
				rest, ok := strings.CutPrefix(word, stem)
				return ok && len([]rune(rest)) <= 4 // "парка", but not "паркетный"
			})
		}) {
			return c, true
		}
	}
	return category{}, false
}

const (
	nearDegrees = 0.15 // about 17 km each way
	maxPlaces   = 8
)

// search finds places for a wish, the nearest first. near is nil when the
// position is not known; then only names can be found.
func (m *Module) search(ctx context.Context, w wish, near *point) ([]place, error) {
	if kind, ok := categoryOf(w.query); ok {
		if near == nil {
			return nil, errNoPosition
		}
		return m.kindNear(ctx, kind, *near)
	}
	for _, query := range []string{w.query, w.heard} {
		if query == "" {
			continue
		}
		found, err := m.named(ctx, query, near)
		if err != nil || len(found) > 0 {
			return found, err
		}
	}
	return nil, nil
}

func (m *Module) kindNear(ctx context.Context, kind category, near point) ([]place, error) {
	query := url.Values{"limit": {"20"}, "osm_tag": kind.tags}
	address := "https://photon.komoot.io/reverse?"
	if kind.named {
		address = "https://photon.komoot.io/api/?"
		query.Set("q", kind.ru)
		query.Set("bbox", box(near))
	} else {
		query.Set("radius", "10")
	}
	found, err := m.photon(ctx, address, query, &near, m.text(kind.ru, kind.en))
	if err != nil {
		return nil, err
	}
	if len(found) == 0 && kind.named {
		return m.kindNear(ctx, category{ru: kind.ru, en: kind.en, tags: []string{"railway:station"}}, near)
	}
	slices.SortStableFunc(found, func(a, b place) int { return cmp.Compare(distance(near, a.At), distance(near, b.At)) })
	return tidy(found), nil
}

// named looks around the owner first and then everywhere.
func (m *Module) named(ctx context.Context, query string, near *point) ([]place, error) {
	values := url.Values{"q": {query}, "limit": {"15"}}
	if near != nil {
		values.Set("bbox", box(*near))
		found, err := m.photon(ctx, "https://photon.komoot.io/api/?", values, near, "")
		if err != nil {
			return nil, err
		}
		if len(found) > 0 {
			// Exactly this name, nearest first; then what the service thinks fits.
			slices.SortStableFunc(found, func(a, b place) int {
				exactA, exactB := strings.EqualFold(a.Name, query), strings.EqualFold(b.Name, query)
				switch {
				case exactA && exactB:
					return cmp.Compare(distance(*near, a.At), distance(*near, b.At))
				case exactA:
					return -1
				case exactB:
					return 1
				}
				return 0
			})
			return tidy(found), nil
		}
		values.Del("bbox")
	}
	found, err := m.photon(ctx, "https://photon.komoot.io/api/?", values, near, "")
	return tidy(found), err
}

func box(p point) string {
	wide := nearDegrees / max(0.1, math.Cos(p.Lat*degree))
	return fmt.Sprintf("%.2f,%.2f,%.2f,%.2f",
		max(-180, p.Lon-wide), max(-90, p.Lat-nearDegrees), min(180, p.Lon+wide), min(90, p.Lat+nearDegrees))
}

// photon asks photon.komoot.io. The position goes out rounded to about 100 m:
// that is enough for the order, and answers can be used again. label names
// places that have no name; without it their address does.
func (m *Module) photon(ctx context.Context, address string, query url.Values, near *point, label string) ([]place, error) {
	if near != nil {
		query.Set("lat", strconv.FormatFloat(near.Lat, 'f', 3, 64))
		query.Set("lon", strconv.FormatFloat(near.Lon, 'f', 3, 64))
	}
	if m.settings.Get().Lang == proto.English {
		query.Set("lang", "en") // without it names come in the local language
	}
	body, err := m.finder.get(ctx, address+query.Encode())
	if err != nil {
		return nil, err
	}
	var got struct {
		Features []struct {
			Properties struct{ Name, Street, Housenumber, City, State, Country string }
			Geometry   struct{ Coordinates []float64 }
		}
	}
	if err := json.Unmarshal(body, &got); err != nil {
		return nil, fmt.Errorf("places: %w", err)
	}
	if got.Features == nil {
		return nil, errors.New("places: the service did not understand the question")
	}
	var found []place
	for _, f := range got.Features {
		if len(f.Geometry.Coordinates) != 2 {
			continue
		}
		p := place{Name: f.Properties.Name, At: point{Lat: f.Geometry.Coordinates[1], Lon: f.Geometry.Coordinates[0]}}
		address := strings.TrimSpace(f.Properties.Street + " " + f.Properties.Housenumber)
		city := cmp.Or(f.Properties.City, f.Properties.State, f.Properties.Country)
		p.Detail = cmp.Or(address, city)
		if near != nil && distance(*near, p.At) > 50_000 {
			p.Detail = city
		}
		if p.Name == "" && label == "" {
			p.Name, p.Detail = address, city
		} else if p.Name == "" {
			p.Name = label
		}
		found = append(found, p)
	}
	return found, nil
}

// tidy drops nameless places and the second entry of the same thing: a station
// is often there as a building, a stop and a square.
func tidy(found []place) []place {
	var kept []place
	for _, p := range found {
		if p.Name == "" || slices.ContainsFunc(kept, func(k place) bool {
			return strings.EqualFold(k.Name, p.Name) && distance(k.At, p.At) < 300
		}) {
			continue
		}
		if kept = append(kept, p); len(kept) == maxPlaces {
			break
		}
	}
	return kept
}
