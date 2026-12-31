package main

import (
	"encoding/json"
	"fmt"
	"time"
)

// The forecast (api.open-meteo.com/v1/forecast), as its JSON answers it. The API sends temperatures in °C and wind in
// km/h; units.go turns them into the user's.

// forecast is the parts of the answer the page and tools read.
type forecast struct {
	Timezone string  `json:"timezone"`
	Current  current `json:"current"`
	Hourly   hourly  `json:"hourly"`
	Daily    daily   `json:"daily"`
}

type current struct {
	Time            string        `json:"time"`
	Temperature     nullableFloat `json:"temperature_2m"`
	Apparent        nullableFloat `json:"apparent_temperature"`
	Humidity        nullableFloat `json:"relative_humidity_2m"`
	WeatherCode     nullableInt   `json:"weather_code"`
	WindSpeed       nullableFloat `json:"wind_speed_10m"`
	WindDirection   nullableFloat `json:"wind_direction_10m"`
	SurfacePressure nullableFloat `json:"surface_pressure"`
	IsDay           nullableInt   `json:"is_day"`
	UVIndex         nullableFloat `json:"uv_index"`
}

type nullableFloat struct {
	Value float64
	OK    bool
}

func (n *nullableFloat) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		n.Value, n.OK = 0, false
		return nil
	}
	var v float64
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	n.Value, n.OK = v, true
	return nil
}

type nullableInt struct {
	Value int
	OK    bool
}

func (n *nullableInt) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		n.Value, n.OK = 0, false
		return nil
	}
	var v int
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	n.Value, n.OK = v, true
	return nil
}

func tempText(v nullableFloat, u temperatureUnit) string {
	if !v.OK {
		return "未知"
	}
	return fmtTemp(v.Value, u)
}

func percentText(v nullableFloat) string {
	if !v.OK {
		return "未知"
	}
	return fmt.Sprintf("%.0f%%", v.Value)
}

func wmoOptional(v nullableInt) (string, string) {
	if !v.OK {
		return "未知", "❓"
	}
	return wmo(v.Value)
}

type hourly struct {
	Time    []string        `json:"time"`
	Temp    []nullableFloat `json:"temperature_2m"`
	Code    []nullableInt   `json:"weather_code"`
	Precip  []nullableFloat `json:"precipitation_probability"`
	UVIndex []nullableFloat `json:"uv_index"`
}

type daily struct {
	Time       []string        `json:"time"`
	Code       []nullableInt   `json:"weather_code"`
	Max        []nullableFloat `json:"temperature_2m_max"`
	Min        []nullableFloat `json:"temperature_2m_min"`
	Precip     []nullableFloat `json:"precipitation_probability_max"`
	UVIndexMax []nullableFloat `json:"uv_index_max"`
	Sunrise    []string        `json:"sunrise"`
	Sunset     []string        `json:"sunset"`
}

// hourTime is the hourly time format Open-Meteo sends (city-local, no seconds).
const hourTime = "2006-01-02T15:04"

// dayTime is the daily time format.
const dayTime = "2006-01-02"

// parseForecast reads an answer; a change of shape is errBadAnswer, not a page of zeros.
func parseForecast(raw []byte) (forecast, error) {
	var f forecast
	if err := json.Unmarshal(raw, &f); err != nil {
		return forecast{}, fmt.Errorf("%w：%v", errBadAnswer, err)
	}
	return f, nil
}

// nowHour is the hour of the current reading, floored, so the next 24 hours start at it.
func (f forecast) nowHour() time.Time {
	t, err := time.Parse(hourTime, f.Current.Time)
	if err != nil {
		return time.Now().Truncate(time.Hour)
	}
	return t.Truncate(time.Hour)
}

// hourPoint is one point of the next-24-hours line.
type hourPoint struct {
	at     time.Time
	temp   float64
	code   nullableInt
	precip nullableFloat
	uv     nullableFloat
}

// next24 skips missing temperatures without extending the 24-hour window past the same local hour tomorrow.
func (f forecast) next24() []hourPoint {
	from := f.nowHour()
	until := from.Add(24 * time.Hour)
	out := make([]hourPoint, 0, 24)
	for i, s := range f.Hourly.Time {
		if i >= len(f.Hourly.Temp) || !f.Hourly.Temp[i].OK {
			continue
		}
		t, err := time.Parse(hourTime, s)
		if err != nil || t.Before(from) || !t.Before(until) {
			continue
		}
		pt := hourPoint{at: t, temp: f.Hourly.Temp[i].Value}
		if i < len(f.Hourly.Code) {
			pt.code = f.Hourly.Code[i]
		}
		if i < len(f.Hourly.Precip) {
			pt.precip = f.Hourly.Precip[i]
		}
		if i < len(f.Hourly.UVIndex) {
			pt.uv = f.Hourly.UVIndex[i]
		}
		out = append(out, pt)
		if len(out) == 24 {
			break
		}
	}
	return out
}

// currentUV reads the current UV index from current.uv_index or the current hour in hourly.uv_index.
func (f forecast) currentUV() nullableFloat {
	if f.Current.UVIndex.OK {
		return f.Current.UVIndex
	}
	from := f.nowHour()
	for i, s := range f.Hourly.Time {
		if i >= len(f.Hourly.UVIndex) || !f.Hourly.UVIndex[i].OK {
			continue
		}
		t, err := time.Parse(hourTime, s)
		if err == nil && t.Equal(from) {
			return f.Hourly.UVIndex[i]
		}
	}
	return nullableFloat{}
}

// day is one row of the 7-day forecast.
type day struct {
	date    time.Time
	code    nullableInt
	max     nullableFloat
	min     nullableFloat
	precip  nullableFloat
	uvMax   nullableFloat
	sunrise string
	sunset  string
}

// days is the daily forecast, at most n days, from today on.
func (f forecast) days(n int) []day {
	var out []day
	for i, s := range f.Daily.Time {
		if len(out) >= n {
			break
		}
		d := day{}
		if t, err := time.Parse(dayTime, s); err == nil {
			d.date = t
		}
		if i < len(f.Daily.Code) {
			d.code = f.Daily.Code[i]
		}
		if i < len(f.Daily.Max) {
			d.max = f.Daily.Max[i]
		}
		if i < len(f.Daily.Min) {
			d.min = f.Daily.Min[i]
		}
		if i < len(f.Daily.Precip) {
			d.precip = f.Daily.Precip[i]
		}
		if i < len(f.Daily.UVIndexMax) {
			d.uvMax = f.Daily.UVIndexMax[i]
		}
		if i < len(f.Daily.Sunrise) {
			d.sunrise = f.Daily.Sunrise[i]
		}
		if i < len(f.Daily.Sunset) {
			d.sunset = f.Daily.Sunset[i]
		}
		out = append(out, d)
	}
	return out
}

// todayHighLow is today's high and low (daily[0]), for the current weather and the now tool.
func (f forecast) todayHighLow() (high, low float64, ok bool) {
	if len(f.Daily.Max) == 0 || len(f.Daily.Min) == 0 || !f.Daily.Max[0].OK || !f.Daily.Min[0].OK {
		return 0, 0, false
	}
	return f.Daily.Max[0].Value, f.Daily.Min[0].Value, true
}

// weekdays are the Chinese names, Sunday first (time.Weekday is Sunday=0).
var weekdays = [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}

// weekday is the day's Chinese weekday name ("" when its date is unknown).
func (d day) weekday() string {
	if d.date.IsZero() {
		return ""
	}
	return weekdays[d.date.Weekday()]
}
