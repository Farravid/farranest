// Package widgets feeds the dashboard widgets. Integrations implement Widget
// so Immich, Home Assistant… can be added without touching the rest.
package widgets

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/settings"
)

type Widget interface {
	Kind() string
	Outbound() []outbound.Destination
	Fetch(ctx context.Context, cfg json.RawMessage) (any, error)
}

type WeatherDay struct {
	Date string  `json:"date"`
	Min  float64 `json:"min"`
	Max  float64 `json:"max"`
	Code int     `json:"code"`
}

type WeatherNow struct {
	Temp     float64 `json:"temp"`
	Code     int     `json:"code"`
	Wind     float64 `json:"wind"`
	Humidity float64 `json:"humidity"`
}

type WeatherData struct {
	Available bool         `json:"available"`
	Reason    string       `json:"reason,omitempty"` // disabled | airgap | error
	Label     string       `json:"label"`
	Units     string       `json:"units"`
	Current   *WeatherNow  `json:"current,omitempty"`
	Daily     []WeatherDay `json:"daily"`
	UpdatedAt *time.Time   `json:"updatedAt,omitempty"`
}

// Weather reads Open-Meteo (no key, optional, blocked in airgap mode).
type Weather struct {
	Settings *settings.Service
	Out      *outbound.Registry
	Demo     func() WeatherData

	mu    sync.Mutex
	cache WeatherData
	at    time.Time
	key   string
}

func (w *Weather) Kind() string { return "weather" }

func (w *Weather) Outbound() []outbound.Destination {
	s := w.Settings.Get().Weather
	return []outbound.Destination{{ID: "weather", Destination: "api.open-meteo.com", Purpose: "Previsión del tiempo para el widget", Module: "home", Optional: true, Enabled: s.Enabled, URL: "https://api.open-meteo.com/v1/forecast"}}
}

func (w *Weather) Fetch(ctx context.Context, _ json.RawMessage) (any, error) { return w.Get(ctx), nil }

func (w *Weather) Get(ctx context.Context) WeatherData {
	s := w.Settings.Get().Weather
	base := WeatherData{Label: s.Label, Units: s.Units, Daily: []WeatherDay{}}
	if w.Demo != nil {
		return w.Demo()
	}
	if !s.Enabled {
		base.Reason = "disabled"
		return base
	}
	if w.Out.Airgap() {
		base.Reason = "airgap"
		return base
	}
	key := fmt.Sprintf("%f,%f,%s", s.Latitude, s.Longitude, s.Units)
	w.mu.Lock()
	if w.key == key && time.Since(w.at) < 15*time.Minute {
		c := w.cache
		w.mu.Unlock()
		return c
	}
	w.mu.Unlock()
	q := url.Values{
		"latitude":      {fmt.Sprint(s.Latitude)},
		"longitude":     {fmt.Sprint(s.Longitude)},
		"current":       {"temperature_2m,relative_humidity_2m,weather_code,wind_speed_10m"},
		"daily":         {"weather_code,temperature_2m_max,temperature_2m_min"},
		"timezone":      {"auto"},
		"forecast_days": {"5"},
	}
	if s.Units == "imperial" {
		q.Set("temperature_unit", "fahrenheit")
		q.Set("wind_speed_unit", "mph")
	}
	req, _ := http.NewRequest(http.MethodGet, "https://api.open-meteo.com/v1/forecast?"+q.Encode(), nil)
	resp, err := w.Out.Do(ctx, "weather", true, req)
	if err != nil {
		base.Reason = "error"
		return base
	}
	defer resp.Body.Close()
	var raw struct {
		Current struct {
			Temp     float64 `json:"temperature_2m"`
			Humidity float64 `json:"relative_humidity_2m"`
			Code     int     `json:"weather_code"`
			Wind     float64 `json:"wind_speed_10m"`
		} `json:"current"`
		Daily struct {
			Time []string  `json:"time"`
			Code []int     `json:"weather_code"`
			Max  []float64 `json:"temperature_2m_max"`
			Min  []float64 `json:"temperature_2m_min"`
		} `json:"daily"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&raw) != nil {
		base.Reason = "error"
		return base
	}
	base.Available = true
	base.Current = &WeatherNow{Temp: raw.Current.Temp, Code: raw.Current.Code, Wind: raw.Current.Wind, Humidity: raw.Current.Humidity}
	for i := range raw.Daily.Time {
		if i < len(raw.Daily.Code) && i < len(raw.Daily.Max) && i < len(raw.Daily.Min) {
			base.Daily = append(base.Daily, WeatherDay{Date: raw.Daily.Time[i], Code: raw.Daily.Code[i], Max: raw.Daily.Max[i], Min: raw.Daily.Min[i]})
		}
	}
	now := time.Now()
	base.UpdatedAt = &now
	w.mu.Lock()
	w.cache, w.at, w.key = base, now, key
	w.mu.Unlock()
	return base
}

type Machine struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Status    string    `json:"status"`
	CPU       float64   `json:"cpu"`
	Mem       float64   `json:"mem"`
	Disk      float64   `json:"disk"`
	CPUSeries []float64 `json:"cpuSeries"`
}

type MachinesData struct {
	Available bool      `json:"available"`
	Machines  []Machine `json:"machines"`
}

// Machines becomes real in phase 2 (farranest-agent); until then only the demo fills it.
type Machines struct {
	Demo func() MachinesData
}

func (m *Machines) Kind() string                     { return "machines" }
func (m *Machines) Outbound() []outbound.Destination { return nil }
func (m *Machines) Fetch(ctx context.Context, _ json.RawMessage) (any, error) {
	return m.Get(), nil
}

func (m *Machines) Get() MachinesData {
	if m.Demo != nil {
		return m.Demo()
	}
	return MachinesData{Available: false, Machines: []Machine{}}
}
