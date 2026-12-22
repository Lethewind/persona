package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	studioQuerySnapshot = "snapshot"
	studioActionRefresh = "refresh"

	studioSourceNote = "天气与空气质量：Open-Meteo；CAMS ENSEMBLE 数据提供方。花粉仅在欧洲花粉季提供，空白表示无数据，不代表浓度为零；信息仅供参考，不作医疗或用药建议。"
	studioPollenNote = "花粉仅在欧洲花粉季提供；无数据不等于浓度为零，仅供参考，不作医疗或用药建议。"
)

type studioCityParams struct {
	City string `json:"city,omitempty"`
}

// studioSnapshot is the typed structured weather payload returned by studio ui.query("snapshot")
// and ui.action("refresh").
type studioSnapshot struct {
	City           studioCity         `json:"city"`
	Cities         []studioCityOption `json:"cities"`
	BadCities      []string           `json:"bad_cities,omitempty"`
	Units          studioUnits        `json:"units"`
	Current        studioCurrent      `json:"current"`
	Hourly         []studioHour       `json:"hourly"`
	Daily          []studioDay        `json:"daily"`
	Air            studioAir          `json:"air"`
	Pollen         studioPollen       `json:"pollen"`
	SummaryText    string             `json:"summary_text"`
	UpdatedAt      string             `json:"updated_at,omitempty"`
	UpdatedDisplay string             `json:"updated_display,omitempty"`
	SourceNote     string             `json:"source_note"`
}

type studioCity struct {
	Name      string  `json:"name"`
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	Timezone  string  `json:"timezone,omitempty"`
}

type studioCityOption struct {
	Name     string `json:"name"`
	Selected bool   `json:"selected"`
}

type studioUnits struct {
	Temperature      string `json:"temperature"`
	TemperatureLabel string `json:"temperature_label"`
	Wind             string `json:"wind"`
	WindLabel        string `json:"wind_label"`
	PressureLabel    string `json:"pressure_label"`
}

type studioCurrent struct {
	ObservedAt          string   `json:"observed_at,omitempty"`
	ObservedDisplay     string   `json:"observed_display,omitempty"`
	Temperature         *float64 `json:"temperature,omitempty"`
	ApparentTemperature *float64 `json:"apparent_temperature,omitempty"`
	Humidity            *float64 `json:"humidity,omitempty"`
	WeatherCode         *int     `json:"weather_code,omitempty"`
	WeatherLabel        string   `json:"weather_label"`
	WeatherEmoji        string   `json:"weather_emoji"`
	IsDay               *bool    `json:"is_day,omitempty"`
	WindSpeed           *float64 `json:"wind_speed,omitempty"`
	WindDirectionDeg    *float64 `json:"wind_direction_deg,omitempty"`
	WindDirectionLabel  string   `json:"wind_direction_label"`
	UVIndex             *float64 `json:"uv_index,omitempty"`
	UVLevel             string   `json:"uv_level,omitempty"`
	PressureHPa         *float64 `json:"pressure_hpa,omitempty"`
	TodayHigh           *float64 `json:"today_high,omitempty"`
	TodayLow            *float64 `json:"today_low,omitempty"`
	Sunrise             string   `json:"sunrise,omitempty"`
	Sunset              string   `json:"sunset,omitempty"`
}

type studioHour struct {
	Time              string   `json:"time"`
	Label             string   `json:"label"`
	ShortLabel        string   `json:"short_label"`
	Temperature       float64  `json:"temperature"`
	WeatherCode       *int     `json:"weather_code,omitempty"`
	WeatherLabel      string   `json:"weather_label,omitempty"`
	PrecipProbability *float64 `json:"precip_probability,omitempty"`
	UVIndex           *float64 `json:"uv_index,omitempty"`
}

type studioDay struct {
	Date              string   `json:"date,omitempty"`
	DateShort         string   `json:"date_short,omitempty"`
	Label             string   `json:"label"`
	Weekday           string   `json:"weekday,omitempty"`
	WeatherCode       *int     `json:"weather_code,omitempty"`
	WeatherLabel      string   `json:"weather_label"`
	High              *float64 `json:"high,omitempty"`
	Low               *float64 `json:"low,omitempty"`
	PrecipProbability *float64 `json:"precip_probability,omitempty"`
	UVIndexMax        *float64 `json:"uv_index_max,omitempty"`
	Sunrise           string   `json:"sunrise,omitempty"`
	Sunset            string   `json:"sunset,omitempty"`
}

type studioAir struct {
	Available   bool            `json:"available"`
	Error       string          `json:"error,omitempty"`
	EuropeanAQI *float64        `json:"european_aqi,omitempty"`
	AQILevel    string          `json:"aqi_level,omitempty"`
	AQITone     string          `json:"aqi_tone,omitempty"`
	PM25        *float64        `json:"pm2_5,omitempty"`
	PM25Level   string          `json:"pm2_5_level,omitempty"`
	PM10        *float64        `json:"pm10,omitempty"`
	Hourly      []studioAirHour `json:"hourly,omitempty"`
}

type studioAirHour struct {
	Time  string   `json:"time"`
	Label string   `json:"label"`
	AQI   *float64 `json:"aqi,omitempty"`
	PM25  *float64 `json:"pm2_5,omitempty"`
	PM10  *float64 `json:"pm10,omitempty"`
}

type studioPollen struct {
	Available bool               `json:"available"`
	Note      string             `json:"note"`
	Species   []studioPollenItem `json:"species,omitempty"`
}

type studioPollenItem struct {
	Key   string  `json:"key"`
	Label string  `json:"label"`
	Value float64 `json:"value"`
	Unit  string  `json:"unit"`
	Level string  `json:"level"`
}

func decodeStudioCityParams(raw json.RawMessage) (studioCityParams, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return studioCityParams{}, nil
	}
	var params studioCityParams
	if err := json.Unmarshal(trimmed, &params); err != nil {
		return studioCityParams{}, &ext.Error{Code: "invalid", Message: "参数格式不正确：" + err.Error()}
	}
	params.City = strings.TrimSpace(params.City)
	return params, nil
}

func (a *app) studioQuery(ctx context.Context, r *ext.QueryRequest) (*wire.UIQueryResult, error) {
	if r.Query != studioQuerySnapshot {
		return nil, &ext.Error{Code: "invalid", Message: fmt.Sprintf("未知查询：%s", r.Query)}
	}
	params, err := decodeStudioCityParams(r.Params)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, renderBudget)
	defer cancel()
	snap, err := a.buildStudioSnapshot(ctx, params.City, false)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return nil, err
	}
	return &wire.UIQueryResult{Data: data}, nil
}

func (a *app) studioAction(ctx context.Context, r *ext.UIRequest) (*wire.UIBundleActionResult, error) {
	if r.Action != studioActionRefresh {
		return nil, &ext.Error{Code: "invalid", Message: fmt.Sprintf("未知操作：%s", r.Action)}
	}
	params, err := decodeStudioCityParams(r.Params)
	if err != nil {
		return nil, err
	}
	city := params.City
	if city == "" && len(r.Values) > 0 {
		city = strings.TrimSpace(r.Values["city"])
	}
	ctx, cancel := context.WithTimeout(ctx, renderBudget)
	defer cancel()
	snap, err := a.buildStudioSnapshot(ctx, city, true)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return nil, err
	}
	return &wire.UIBundleActionResult{
		Toast: fmt.Sprintf("已刷新 %s 天气", snap.City.Name),
		Data:  data,
	}, nil
}

func (a *app) buildStudioSnapshot(ctx context.Context, requestedCity string, refresh bool) (studioSnapshot, error) {
	cfg, cities, badCities := a.snapshotConfig()
	selected, ok := cityByName(cities, requestedCity)
	if !ok {
		return studioSnapshot{}, &ext.Error{Code: "invalid", Message: fmt.Sprintf("未配置的城市：%s", clip(requestedCity, 80))}
	}

	located, err := a.locate(ctx, selected)
	if err != nil {
		return studioSnapshot{}, fmt.Errorf("%s：%w", clip(selected.Name, 80), err)
	}
	fresh := freshness(refresh)
	f, rd, err := a.readForecast(ctx, located, fresh)
	if err != nil {
		return studioSnapshot{}, err
	}
	if located.Timezone == "" && f.Timezone != "" {
		located.Timezone = f.Timezone
	}

	u, w := cfg.tempUnit(), cfg.windUnit()
	cityOpts := make([]studioCityOption, 0, len(cities))
	for _, c := range cities {
		cityOpts = append(cityOpts, studioCityOption{
			Name:     c.Name,
			Selected: c.Name == selected.Name,
		})
	}
	var badNames []string
	for _, c := range badCities {
		n := strings.TrimSpace(c.Name)
		if n == "" {
			n = "（未命名）"
		}
		badNames = append(badNames, n)
	}

	cur := buildStudioCurrent(f, u, w)
	hourly := buildStudioHourly(f, u)
	daily := buildStudioDaily(f, u)
	airSnap, pollenSnap := a.buildStudioAirAndPollen(ctx, located, fresh)

	snap := studioSnapshot{
		City: studioCity{
			Name:      located.Name,
			Latitude:  located.Latitude,
			Longitude: located.Longitude,
			Timezone:  located.Timezone,
		},
		Cities:    cityOpts,
		BadCities: badNames,
		Units: studioUnits{
			Temperature:      string(u),
			TemperatureLabel: u.tempLabel(),
			Wind:             string(w),
			WindLabel:        w.windLabel(),
			PressureLabel:    "hPa",
		},
		Current:    cur,
		Hourly:     hourly,
		Daily:      daily,
		Air:        airSnap,
		Pollen:     pollenSnap,
		SourceNote: studioSourceNote,
	}
	if !rd.at.IsZero() {
		loc := locFor(located)
		snap.UpdatedAt = rd.at.UTC().Format(time.RFC3339)
		snap.UpdatedDisplay = rd.at.In(loc).Format("15:04")
	}
	snap.SummaryText = formatStudioSummary(snap)
	return snap, nil
}

func buildStudioCurrent(f forecast, u temperatureUnit, w windUnit) studioCurrent {
	c := f.Current
	desc, emoji := wmoOptional(c.WeatherCode)
	out := studioCurrent{
		ObservedAt:      c.Time,
		ObservedDisplay: curTime(c.Time),
		WeatherLabel:    desc,
		WeatherEmoji:    emoji,
	}
	if c.Temperature.OK {
		v := u.temp(c.Temperature.Value)
		out.Temperature = &v
	}
	if c.Apparent.OK {
		v := u.temp(c.Apparent.Value)
		out.ApparentTemperature = &v
	}
	if c.Humidity.OK {
		v := round1(c.Humidity.Value)
		out.Humidity = &v
	}
	if c.WeatherCode.OK {
		v := c.WeatherCode.Value
		out.WeatherCode = &v
	}
	if c.IsDay.OK {
		v := c.IsDay.Value != 0
		out.IsDay = &v
	}
	if c.WindSpeed.OK {
		v := w.wind(c.WindSpeed.Value)
		out.WindSpeed = &v
		if c.WindSpeed.Value > 0 {
			out.WindDirectionLabel = windDirLabel(c.WindDirection)
		} else {
			out.WindDirectionLabel = "无风"
		}
	} else {
		out.WindDirectionLabel = "未知"
	}
	if c.WindDirection.OK {
		v := round1(c.WindDirection.Value)
		out.WindDirectionDeg = &v
	}
	if uv := f.currentUV(); uv.OK {
		v := round1(uv.Value)
		out.UVIndex = &v
		out.UVLevel = uvLevel(v)
	}
	if c.SurfacePressure.OK {
		v := round1(c.SurfacePressure.Value)
		out.PressureHPa = &v
	}
	if hi, lo, ok := f.todayHighLow(); ok {
		hv, lv := u.temp(hi), u.temp(lo)
		out.TodayHigh, out.TodayLow = &hv, &lv
	}
	if len(f.Daily.Sunrise) > 0 {
		out.Sunrise = clockPart(f.Daily.Sunrise[0])
	}
	if len(f.Daily.Sunset) > 0 {
		out.Sunset = clockPart(f.Daily.Sunset[0])
	}
	return out
}

func buildStudioHourly(f forecast, u temperatureUnit) []studioHour {
	pts := f.next24()
	out := make([]studioHour, 0, len(pts))
	for _, h := range pts {
		item := studioHour{
			Time:        h.at.Format(hourTime),
			Label:       h.at.Format("15:04"),
			ShortLabel:  h.at.Format("15") + "时",
			Temperature: u.temp(h.temp),
		}
		if h.code.OK {
			v := h.code.Value
			item.WeatherCode = &v
			item.WeatherLabel = wmoText(v)
		}
		if h.precip.OK {
			v := round1(h.precip.Value)
			item.PrecipProbability = &v
		}
		if h.uv.OK {
			v := round1(h.uv.Value)
			item.UVIndex = &v
		}
		out = append(out, item)
	}
	return out
}

func buildStudioDaily(f forecast, u temperatureUnit) []studioDay {
	ds := f.days(7)
	out := make([]studioDay, 0, len(ds))
	for i, d := range ds {
		desc, _ := wmoOptional(d.code)
		wk := d.weekday()
		label := wk
		switch i {
		case 0:
			label = "今天"
		case 1:
			label = "明天"
		}
		if label == "" {
			if !d.date.IsZero() {
				label = d.date.Format("01/02")
			} else {
				label = "未知日期"
			}
		}
		item := studioDay{
			Label:        label,
			Weekday:      wk,
			WeatherLabel: desc,
			Sunrise:      clockPart(d.sunrise),
			Sunset:       clockPart(d.sunset),
		}
		if !d.date.IsZero() {
			item.Date = d.date.Format(dayTime)
			item.DateShort = d.date.Format("01/02")
		}
		if d.code.OK {
			v := d.code.Value
			item.WeatherCode = &v
		}
		if d.max.OK {
			v := u.temp(d.max.Value)
			item.High = &v
		}
		if d.min.OK {
			v := u.temp(d.min.Value)
			item.Low = &v
		}
		if d.precip.OK {
			v := round1(d.precip.Value)
			item.PrecipProbability = &v
		}
		if d.uvMax.OK {
			v := round1(d.uvMax.Value)
			item.UVIndexMax = &v
		}
		out = append(out, item)
	}
	return out
}

func (a *app) buildStudioAirAndPollen(ctx context.Context, c City, fresh time.Duration) (studioAir, studioPollen) {
	airOut := studioAir{}
	pollenOut := studioPollen{Note: studioPollenNote}

	q, _, err := a.readAirOutlook(ctx, c, fresh)
	if err != nil {
		// Fall back to current-only air endpoint if the outlook query failed.
		qCur, _, curErr := a.readAir(ctx, c, fresh)
		if curErr != nil {
			airOut.Error = clip(oneLine(err.Error()), 200)
			return airOut, pollenOut
		}
		q = qCur
	}

	if q.Current.EuropeanAQI != nil {
		v := round1(*q.Current.EuropeanAQI)
		airOut.EuropeanAQI = &v
		airOut.AQILevel = aqiLevel(v)
		airOut.AQITone = aqiTone(v)
		airOut.Available = true
	}
	if q.Current.PM25 != nil {
		v := round1(*q.Current.PM25)
		airOut.PM25 = &v
		airOut.PM25Level = pm25Level(v)
		airOut.Available = true
	}
	if q.Current.PM10 != nil {
		v := round1(*q.Current.PM10)
		airOut.PM10 = &v
		airOut.Available = true
	}

	hours := q.outlook()
	for _, pt := range hours[:min(12, len(hours))] {
		item := studioAirHour{
			Time:  pt.At.Format(hourTime),
			Label: pt.At.Format("15:04"),
		}
		if pt.AQI != nil {
			v := round1(*pt.AQI)
			item.AQI = &v
		}
		if pt.PM25 != nil {
			v := round1(*pt.PM25)
			item.PM25 = &v
		}
		if pt.PM10 != nil {
			v := round1(*pt.PM10)
			item.PM10 = &v
		}
		airOut.Hourly = append(airOut.Hourly, item)
	}

	if len(hours) > 0 && len(hours[0].Pollen) > 0 {
		pollenOut.Available = true
		for _, item := range hours[0].Pollen {
			v := round1(item.Value)
			pollenOut.Species = append(pollenOut.Species, studioPollenItem{
				Key:   item.Species,
				Label: pollenLabel(item.Species),
				Value: v,
				Unit:  "grains/m³",
				Level: pollenLevel(v),
			})
		}
	}
	return airOut, pollenOut
}

func formatStudioSummary(snap studioSnapshot) string {
	var parts []string
	head := fmt.Sprintf("%s天气", snap.City.Name)
	if snap.Current.ObservedDisplay != "" {
		head += fmt.Sprintf("（%s）", snap.Current.ObservedDisplay)
	}
	head += "：" + snap.Current.WeatherLabel
	if snap.Current.Temperature != nil {
		head += fmt.Sprintf(" %s%s", trimZero(*snap.Current.Temperature), snap.Units.TemperatureLabel)
	}
	if snap.Current.ApparentTemperature != nil {
		head += fmt.Sprintf("，体感 %s%s", trimZero(*snap.Current.ApparentTemperature), snap.Units.TemperatureLabel)
	}
	parts = append(parts, head)

	var detail []string
	if snap.Current.TodayLow != nil && snap.Current.TodayHigh != nil {
		detail = append(detail, fmt.Sprintf("今日 %s~%s%s", trimZero(*snap.Current.TodayLow), trimZero(*snap.Current.TodayHigh), snap.Units.TemperatureLabel))
	}
	if snap.Current.Humidity != nil {
		detail = append(detail, fmt.Sprintf("湿度 %s%%", trimZero(*snap.Current.Humidity)))
	}
	if snap.Current.WindSpeed != nil {
		if *snap.Current.WindSpeed > 0 {
			detail = append(detail, fmt.Sprintf("%s %s %s", snap.Current.WindDirectionLabel, trimZero(*snap.Current.WindSpeed), snap.Units.WindLabel))
		} else {
			detail = append(detail, "无风")
		}
	}
	if snap.Current.UVIndex != nil {
		detail = append(detail, fmt.Sprintf("紫外线 %s（%s）", trimZero(*snap.Current.UVIndex), snap.Current.UVLevel))
	}
	if snap.Current.PressureHPa != nil {
		detail = append(detail, fmt.Sprintf("气压 %s %s", trimZero(*snap.Current.PressureHPa), snap.Units.PressureLabel))
	}
	if len(detail) > 0 {
		parts = append(parts, strings.Join(detail, " · "))
	}

	if snap.Air.Available && snap.Air.EuropeanAQI != nil {
		airLine := fmt.Sprintf("空气质量：AQI %.0f（%s）", *snap.Air.EuropeanAQI, snap.Air.AQILevel)
		if snap.Air.PM25 != nil {
			airLine += fmt.Sprintf(" · PM2.5 %s µg/m³", trimZero(*snap.Air.PM25))
		}
		parts = append(parts, airLine)
	}
	return strings.Join(parts, "\n")
}

func clockPart(raw string) string {
	if t, err := time.Parse(hourTime, raw); err == nil {
		return t.Format("15:04")
	}
	if idx := strings.IndexByte(raw, 'T'); idx >= 0 && idx+1 < len(raw) {
		return raw[idx+1:]
	}
	return ""
}

func uvLevel(uv float64) string {
	switch {
	case uv < 3:
		return "低"
	case uv < 6:
		return "中等"
	case uv < 8:
		return "强"
	case uv < 11:
		return "很强"
	default:
		return "极强"
	}
}

func aqiTone(aqi float64) string {
	switch {
	case aqi < 20:
		return "good"
	case aqi < 40:
		return "fair"
	case aqi < 60:
		return "moderate"
	case aqi < 80:
		return "poor"
	case aqi < 100:
		return "very_poor"
	default:
		return "extreme"
	}
}

func pollenLevel(v float64) string {
	switch {
	case v <= 0:
		return "极低"
	case v < 15:
		return "低"
	case v < 50:
		return "中"
	case v < 150:
		return "高"
	default:
		return "极高"
	}
}
