package weather

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/veqri/veqri/internal/proto"
)

var errNoCity = errors.New("no such city")

// service talks to open-meteo.com, which needs no key.
type service struct{ client *http.Client }

var openMeteo = service{client: &http.Client{Timeout: 15 * time.Second}}

func (s service) get(ctx context.Context, address string, query url.Values, into any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address+"?"+query.Encode(), nil)
	if err != nil {
		return err
	}
	request.Header.Set("User-Agent", "VEQRI/0.2")
	response, err := s.client.Do(request)
	if err != nil {
		// The error of the client quotes the address, and with it the place.
		var failed *url.Error
		if errors.As(err, &failed) {
			err = failed.Err
		}
		return fmt.Errorf("open-meteo: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("open-meteo answered %s", response.Status)
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(into); err != nil {
		return fmt.Errorf("open-meteo: %w", err)
	}
	return nil
}

func (s service) forecast(ctx context.Context, where place) (*report, error) {
	var got struct {
		Offset  int `json:"utc_offset_seconds"`
		Current struct {
			Temp  float64 `json:"temperature_2m"`
			Feels float64 `json:"apparent_temperature"`
			Code  int     `json:"weather_code"`
			Wind  float64 `json:"wind_speed_10m"`
		} `json:"current"`
		Hourly struct {
			Time   []string  `json:"time"`
			Temp   []float64 `json:"temperature_2m"`
			Code   []int     `json:"weather_code"`
			Chance []int     `json:"precipitation_probability"`
		} `json:"hourly"`
		Daily struct {
			Time   []string  `json:"time"`
			Code   []int     `json:"weather_code"`
			Max    []float64 `json:"temperature_2m_max"`
			Min    []float64 `json:"temperature_2m_min"`
			Chance []int     `json:"precipitation_probability_max"`
		} `json:"daily"`
	}
	err := s.get(ctx, "https://api.open-meteo.com/v1/forecast", url.Values{
		"latitude":        {strconv.FormatFloat(where.Lat, 'f', 2, 64)},
		"longitude":       {strconv.FormatFloat(where.Lon, 'f', 2, 64)},
		"current":         {"temperature_2m,apparent_temperature,weather_code,wind_speed_10m"},
		"hourly":          {"temperature_2m,weather_code,precipitation_probability"},
		"daily":           {"weather_code,temperature_2m_max,temperature_2m_min,precipitation_probability_max"},
		"wind_speed_unit": {"ms"},
		"timezone":        {"auto"},
		"forecast_days":   {"7"},
	}, &got)
	if err != nil {
		return nil, err
	}
	hours, days := got.Hourly, got.Daily
	if len(hours.Time) == 0 || len(hours.Temp) != len(hours.Time) || len(hours.Code) != len(hours.Time) || len(hours.Chance) != len(hours.Time) ||
		len(days.Code) != len(days.Time) || len(days.Max) != len(days.Time) || len(days.Min) != len(days.Time) || len(days.Chance) != len(days.Time) {
		return nil, errors.New("open-meteo: the forecast is not complete")
	}
	r := &report{
		Place: where, FetchedAt: time.Now(), Offset: got.Offset,
		Feels: got.Current.Feels, Wind: got.Current.Wind,
		Current: hour{At: time.Now(), Temp: got.Current.Temp, Code: got.Current.Code},
	}
	for i, text := range hours.Time {
		at, err := time.ParseInLocation("2006-01-02T15:04", text, r.zone())
		if err != nil {
			return nil, fmt.Errorf("open-meteo: %w", err)
		}
		r.Hours = append(r.Hours, hour{At: at, Temp: hours.Temp[i], Code: hours.Code[i], Chance: hours.Chance[i]})
	}
	for i, text := range days.Time {
		at, err := time.ParseInLocation(time.DateOnly, text, r.zone())
		if err != nil {
			return nil, fmt.Errorf("open-meteo: %w", err)
		}
		r.Days = append(r.Days, day{At: at, Min: days.Min[i], Max: days.Max[i], Code: days.Code[i], Chance: days.Chance[i]})
	}
	return r, nil
}

// city finds a city by a spoken name, also in the form "в Казани".
func (s service) city(ctx context.Context, name string, lang proto.Lang) (place, error) {
	type found struct {
		Name       string  `json:"name"`
		Lat        float64 `json:"latitude"`
		Lon        float64 `json:"longitude"`
		Population int     `json:"population"`
	}
	var best found
	for _, name := range nominatives(name) {
		var got struct {
			Results []found `json:"results"`
		}
		err := s.get(ctx, "https://geocoding-api.open-meteo.com/v1/search",
			url.Values{"name": {name}, "count": {"10"}, "language": {string(lang)}}, &got)
		if err != nil {
			return place{}, err
		}
		for _, one := range got.Results {
			// The search also returns names that only begin alike, and names in
			// other languages: a "Berlin" is answered with "Берлин".
			if isRussian(name) && !strings.EqualFold(plain(one.Name), plain(name)) && lang == proto.Russian {
				continue
			}
			if best.Name == "" || one.Population > best.Population {
				best = one
			}
		}
		if best.Population > 50_000 {
			break
		}
	}
	if best.Name == "" {
		return place{}, errNoCity
	}
	return place{Name: best.Name, Lat: best.Lat, Lon: best.Lon}, nil
}

func plain(name string) string { return strings.ReplaceAll(strings.ToLower(name), "ё", "е") }

func isRussian(name string) bool {
	return strings.ContainsFunc(name, func(r rune) bool { return r >= 'А' && r <= 'я' })
}

var irregular = map[string]string{
	"питере": "Санкт-Петербург", "питер": "Санкт-Петербург", "спб": "Санкт-Петербург",
	"петербурге": "Санкт-Петербург", "петербург": "Санкт-Петербург", "орле": "Орёл", "мск": "Москва",
}

// ending replaces the end of a word after "в" with the ends it may have in the
// nominative. The first match counts, so longer ends come first.
type ending struct {
	end string
	to  []string
}

var nounEnds = []ending{
	{"ии", []string{"ия", "ии"}}, // Софии, Тбилиси is not affected
	{"ове", []string{"ов", "ово"}},
	{"еве", []string{"ев", "ево"}},
	{"ине", []string{"ин", "ина", "ино"}},
	{"ае", []string{"ай"}},
	{"ое", []string{"ой", "ое"}},
	{"ле", []string{"ль", "ла", "л", "ле"}}, // Ярославле, Туле
	{"е", []string{"", "а", "е"}},
	{"и", []string{"ь", "и", "я"}},
	{"ках", []string{"ки"}},
	{"щах", []string{"щи"}},
	{"ах", []string{"ы", "и"}},
	{"у", []string{"", "у"}},
}

var adjectiveEnds = []ending{
	{"нем", []string{"ний"}},
	{"ком", []string{"кий"}},
	{"ом", []string{"ый", "ой"}},
	{"ой", []string{"ая"}},
	{"ых", []string{"ые"}},
	{"их", []string{"ие"}},
}

// nominatives guesses what "в Нижнем Новгороде" is called on a map. The name as
// it was heard always stays among the guesses.
func nominatives(name string) []string {
	if known, ok := irregular[strings.ToLower(name)]; ok {
		return []string{known}
	}
	if !isRussian(name) {
		return []string{name}
	}
	words := strings.Fields(name)
	last := len(words) - 1
	for i := range last {
		if changed := swap(words[i], adjectiveEnds); len(changed) > 0 {
			words[i] = changed[0]
		}
	}
	// Only the first part of "Ростове-на-Дону" changes, and only the last one of
	// "Санкт-Петербурге".
	head, noun, tail := "", words[last], ""
	if i := strings.Index(noun, "-на-"); i > 0 {
		noun, tail = noun[:i], noun[i:]
	} else if i := strings.LastIndex(noun, "-"); i > 0 {
		head, noun = noun[:i+1], noun[i+1:]
	}
	var guesses []string
	for _, changed := range swap(noun, nounEnds) {
		words[last] = head + changed + tail
		guesses = append(guesses, strings.Join(words, " "))
	}
	if !slices.Contains(guesses, name) {
		guesses = append(guesses, name)
	}
	return guesses
}

func swap(word string, ends []ending) []string {
	for _, e := range ends {
		if stem, ok := strings.CutSuffix(word, e.end); ok && len([]rune(stem)) > 1 {
			var changed []string
			for _, to := range e.to {
				changed = append(changed, stem+to)
			}
			return changed
		}
	}
	return nil
}
