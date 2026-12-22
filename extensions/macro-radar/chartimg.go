package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
)

type fontPack struct {
	regular *opentype.Font
	bold    *opentype.Font
	hasCJK  bool
}

var (
	fontOnce sync.Once
	fonts    fontPack
)

func loadFonts() fontPack {
	fontOnce.Do(func() {
		// Try macOS and Linux CJK system fonts first (supports crisp Chinese + English + arrows).
		cjkCandidates := []struct {
			path      string
			regIndex  int
			boldIndex int
		}{
			{"/System/Library/Fonts/Hiragino Sans GB.ttc", 0, 1},
			{"/System/Library/Fonts/STHeiti Medium.ttc", 0, 0},
			{"/System/Library/Fonts/STHeiti Light.ttc", 0, 0},
			{"/System/Library/Fonts/Supplemental/Arial Unicode.ttf", 0, 0},
			{"/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc", 2, 2},
			{"/usr/share/fonts/truetype/wqy/wqy-zenhei.ttc", 0, 0},
		}
		for _, c := range cjkCandidates {
			raw, err := os.ReadFile(c.path)
			if err != nil {
				continue
			}
			if strings.HasSuffix(strings.ToLower(c.path), ".ttc") {
				col, err := opentype.ParseCollection(raw)
				if err != nil || col.NumFonts() == 0 {
					continue
				}
				ri := min(c.regIndex, col.NumFonts()-1)
				bi := min(c.boldIndex, col.NumFonts()-1)
				rf, err1 := col.Font(ri)
				bf, err2 := col.Font(bi)
				if err1 == nil {
					if err2 != nil {
						bf = rf
					}
					fonts = fontPack{regular: rf, bold: bf, hasCJK: true}
					return
				}
			} else {
				f, err := opentype.Parse(raw)
				if err == nil {
					fonts = fontPack{regular: f, bold: f, hasCJK: true}
					return
				}
			}
		}
		// Always-available pure-Go embedded fallback.
		rf, _ := opentype.Parse(goregular.TTF)
		bf, _ := opentype.Parse(gobold.TTF)
		fonts = fontPack{regular: rf, bold: bf, hasCJK: false}
	})
	return fonts
}

func newFace(f *opentype.Font, size float64) font.Face {
	if f == nil {
		return nil
	}
	face, err := opentype.NewFace(f, &opentype.FaceOptions{
		Size:    size,
		DPI:     72,
		Hinting: font.HintingFull,
	})
	if err != nil {
		return nil
	}
	return face
}

type chartThemeSpec struct {
	Key          string
	Title        string
	ENFallback   string
	Symbol       string
	Unit         string
	Decimals     int
	LineColor    color.NRGBA
	FillColor    color.NRGBA
	InverseYield bool // true for ^TNX (up arrow = higher yield = bearish for bond price)
}

func chartSpecFor(marketKey string) chartThemeSpec {
	switch marketKey {
	case marketUS10Y, marketUSBond:
		return chartThemeSpec{
			Key:          marketUS10Y,
			Title:        "美债 · 10年期收益率",
			ENFallback:   "US 10Y Treasury Yield",
			Symbol:       "^TNX",
			Unit:         "%",
			Decimals:     2,
			LineColor:    color.NRGBA{154, 96, 42, 255}, // burnished bronze
			FillColor:    color.NRGBA{180, 122, 64, 46},
			InverseYield: true,
		}
	case marketGold:
		return chartThemeSpec{
			Key:        marketGold,
			Title:      "金价 · COMEX 黄金期货",
			ENFallback: "COMEX Gold Futures",
			Symbol:     "GC=F",
			Unit:       "",
			Decimals:   1,
			LineColor:  color.NRGBA{156, 121, 44, 255}, // antique champagne gold
			FillColor:  color.NRGBA{184, 148, 66, 48},
		}
	case marketHKEquity:
		return chartThemeSpec{
			Key:        marketHKEquity,
			Title:      "港股 · 恒生指数",
			ENFallback: "Hang Seng Index",
			Symbol:     "^HSI",
			Unit:       "",
			Decimals:   0,
			LineColor:  color.NRGBA{92, 79, 138, 255}, // dusty iris slate
			FillColor:  color.NRGBA{114, 100, 162, 42},
		}
	case marketAShare:
		return chartThemeSpec{
			Key:        marketAShare,
			Title:      "A股 · 上证指数",
			ENFallback: "Shanghai Composite",
			Symbol:     "000001.SS",
			Unit:       "",
			Decimals:   1,
			LineColor:  color.NRGBA{158, 59, 64, 255}, // muted cinnabar burgundy
			FillColor:  color.NRGBA{178, 76, 82, 40},
		}
	default:
		return chartThemeSpec{
			Key:        marketUSEquity,
			Title:      "美股 · 标普500指数",
			ENFallback: "S&P 500 Index",
			Symbol:     "^GSPC",
			Unit:       "",
			Decimals:   1,
			LineColor:  color.NRGBA{43, 76, 126, 255}, // oxford slate navy
			FillColor:  color.NRGBA{59, 98, 156, 42},
		}
	}
}

type arrowEvent struct {
	Date      string
	Time      time.Time
	Title     string
	Score     float64 // positive = pushes THIS Y-axis UP; negative = pushes THIS Y-axis DOWN
	RawImpact float64 // bullish(+) / bearish(-) for the asset itself
	IsFuture  bool
	HasActual bool
	Pinned    bool
}

// renderAnnotatedChartPNG renders a 1280x720 crisp PNG chart with the real price/yield curve on the Y-axis
// and directional macro-event impact arrows overlaid directly on BOTH historical (released) and upcoming timelines.
// When monthStr ("YYYY-MM") refers to a past month, it renders that entire month's real historical review.
func renderAnnotatedChartPNG(marketKey, monthStr string, d Data, now time.Time, loc *time.Location) ([]byte, error) {
	if loc == nil {
		loc = time.Local
	}
	const (
		W = 1280
		H = 720

		plotL = 96.0
		plotR = 1236.0
		plotT = 112.0
		plotB = 626.0
	)
	spec := chartSpecFor(marketKey)
	fp := loadFonts()
	titleFace := newFace(fp.bold, 25)
	subFace := newFace(fp.regular, 14)
	axisFace := newFace(fp.regular, 13)
	labelFace := newFace(fp.bold, 13)
	smallFace := newFace(fp.regular, 12)
	defer func() {
		for _, f := range []font.Face{titleFace, subFace, axisFace, labelFace, smallFace} {
			if f != nil {
				_ = f.Close()
			}
		}
	}()

	img := image.NewRGBA(image.Rect(0, 0, W, H))
	bgCol := color.NRGBA{252, 251, 249, 255} // warm alabaster editorial paper
	draw.Draw(img, img.Bounds(), &image.Uniform{bgCol}, image.Point{}, draw.Src)

	// Determine timeline mode: current rolling month, past historical month review, or future month preview.
	localNow := now.In(loc)
	todayStart := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
	todayStr := todayStart.Format("2006-01-02")
	curMonthStr := todayStart.Format("2006-01")

	isPastMonth := false
	isFutureMonth := false
	monthLabelZH := ""
	startDate := todayStart.AddDate(0, 0, -35)
	endDate := todayStart.AddDate(0, 0, 24)
	maxHistArrows, maxFutArrows := 5, 6

	if mt, err := time.ParseInLocation("2006-01", strings.TrimSpace(monthStr), loc); err == nil {
		mFirst := time.Date(mt.Year(), mt.Month(), 1, 0, 0, 0, 0, loc)
		mLast := time.Date(mt.Year(), mt.Month()+1, 0, 0, 0, 0, 0, loc)
		monthLabelZH = fmt.Sprintf("%d年%d月", mt.Year(), int(mt.Month()))
		switch {
		case monthStr < curMonthStr:
			isPastMonth = true
			startDate = mFirst
			endDate = mLast
			maxHistArrows, maxFutArrows = 9, 0
		case monthStr > curMonthStr:
			isFutureMonth = true
			startDate = todayStart.AddDate(0, 0, -14)
			endDate = mLast
			maxHistArrows, maxFutArrows = 2, 7
		default:
			// Current month: always include day 1 of the current month AND at least 35d history + rest of month!
			if mFirst.Before(startDate) {
				startDate = mFirst
			}
			if mLast.After(endDate) {
				endDate = mLast
			}
		}
	} else {
		// Default current month.
		mFirst := time.Date(todayStart.Year(), todayStart.Month(), 1, 0, 0, 0, 0, loc)
		mLast := time.Date(todayStart.Year(), todayStart.Month()+1, 0, 0, 0, 0, 0, loc)
		if mFirst.Before(startDate) {
			startDate = mFirst
		}
		if mLast.After(endDate) {
			endDate = mLast
		}
	}
	startStr := startDate.Format("2006-01-02")
	endStr := endDate.Format("2006-01-02")

	ms := d.Markets[spec.Key]
	curveEndStr := todayStr
	if isPastMonth {
		curveEndStr = endStr
	}
	pts := make([]MarketPoint, 0, len(ms.Points))
	for _, pt := range ms.Points {
		if pt.Date >= startStr && pt.Date <= curveEndStr && pt.Close > 0 {
			pts = append(pts, pt)
		}
	}
	if len(pts) == 0 && !isPastMonth && len(ms.Points) > 0 {
		// Fall back to last 30 points if clock differs from latest fetched dates.
		n := len(ms.Points)
		if n > 30 {
			pts = append(pts, ms.Points[n-30:]...)
		} else {
			pts = append(pts, ms.Points...)
		}
	}

	// Build balanced directional arrows across BOTH historical (released) and upcoming windows.
	arrows := selectArrowEventsSplit(d.Events, spec.Key, startStr, endStr, todayStr, maxHistArrows, maxFutArrows, loc)

	// Determine timeline X mapping [minT .. maxT].
	minT := startDate
	if len(pts) > 0 && !isPastMonth {
		if t0, err := time.ParseInLocation("2006-01-02", pts[0].Date, loc); err == nil && t0.Before(minT) {
			minT = t0
		}
	}
	maxT := endDate
	if !isPastMonth {
		for _, ae := range arrows {
			if ae.Time.After(maxT) {
				maxT = ae.Time
			}
		}
		maxT = maxT.AddDate(0, 0, 2) // right breathing room
	} else {
		maxT = maxT.AddDate(0, 0, 1)
	}
	totalSec := maxT.Sub(minT).Seconds()
	if totalSec <= 0 {
		totalSec = 86400
	}
	xOfTime := func(t time.Time) float64 {
		ratio := t.Sub(minT).Seconds() / totalSec
		if ratio < 0 {
			ratio = 0
		}
		if ratio > 1 {
			ratio = 1
		}
		return plotL + ratio*(plotR-plotL)
	}
	xOfDate := func(ds string) float64 {
		t, err := time.ParseInLocation("2006-01-02", ds, loc)
		if err != nil {
			return plotL
		}
		return xOfTime(t)
	}

	// Determine Y scale from real market closes + generous vertical padding for arrows and callout pills.
	minV, maxV := math.MaxFloat64, -math.MaxFloat64
	for _, pt := range pts {
		if pt.Close < minV {
			minV = pt.Close
		}
		if pt.Close > maxV {
			maxV = pt.Close
		}
	}
	if len(pts) == 0 {
		minV, maxV = 95, 105
	}
	span := maxV - minV
	if span <= 1e-6 {
		span = math.Max(1.0, math.Abs(maxV)*0.04)
	}
	yMin := minV - span*0.44
	yMax := maxV + span*0.44
	yOfVal := func(v float64) float64 {
		r := (v - yMin) / (yMax - yMin)
		if r < 0.02 {
			r = 0.02
		}
		if r > 0.98 {
			r = 0.98
		}
		return plotB - r*(plotB-plotT)
	}

	// 1. Draw shaded future catalyst zone right of "today" (omitted in pure past-month review).
	todayX := xOfTime(todayStart)
	if !isPastMonth {
		if len(pts) > 0 {
			if lastT, err := time.ParseInLocation("2006-01-02", pts[len(pts)-1].Date, loc); err == nil {
				if lastT.After(todayStart) {
					todayX = xOfTime(lastT)
				}
			}
		}
		fillRect(img, int(todayX), int(plotT), int(plotR), int(plotB), color.NRGBA{244, 242, 238, 255})
	}

	// 2. Horizontal Y-axis gridlines & real price/yield labels.
	gridCol := color.NRGBA{232, 229, 223, 255}
	axisTextCol := color.NRGBA{120, 126, 136, 255}
	ticks := 5
	for i := 0; i <= ticks; i++ {
		val := yMin + float64(i)*(yMax-yMin)/float64(ticks)
		y := yOfVal(val)
		drawLine(img, plotL, y, plotR, y, 1.0, gridCol)
		lbl := formatAxisValue(val, spec)
		drawTextRight(img, axisFace, lbl, int(plotL)-10, int(y)+4, axisTextCol)
	}
	// Outer subtle border for plot box.
	drawLine(img, plotL, plotB, plotR, plotB, 1.2, color.NRGBA{210, 206, 198, 255})
	drawLine(img, plotL, plotT, plotL, plotB, 1.0, color.NRGBA{222, 218, 210, 255})

	// Track occupied boxes so pills never collide with reserved labels, other pills, or the latest price tag.
	type rectBox struct{ x1, y1, x2, y2 float64 }
	placed := make([]rectBox, 0, len(arrows)+6)

	// 3. Draw vertical "Today" dashed separator and zone watermarks.
	if !isPastMonth {
		drawDashedLine(img, todayX, plotT, todayX, plotB, 1.3, 5, 5, color.NRGBA{168, 165, 158, 255})
		histLabel := "← 历史已落地事件复盘"
		if !fp.hasCJK {
			histLabel = "< Historical Releases"
		}
		histW := measureText(smallFace, histLabel)
		drawText(img, smallFace, histLabel, int(plotL)+10, int(plotT)+19, color.NRGBA{134, 132, 126, 255})
		placed = append(placed, rectBox{plotL + 4, plotT + 2, plotL + float64(histW) + 18, plotT + 28})

		zoneLabel := "未来事件催化推演区 →"
		if !fp.hasCJK {
			zoneLabel = "Upcoming Macro Catalysts >"
		}
		zoneW := measureText(smallFace, zoneLabel)
		drawTextRight(img, smallFace, zoneLabel, int(plotR)-10, int(plotT)+19, color.NRGBA{134, 132, 126, 255})
		placed = append(placed, rectBox{plotR - float64(zoneW) - 18, plotT + 2, plotR - 4, plotT + 28})
	} else {
		revLabel := fmt.Sprintf("%s 历史行情与已落地事件复盘", monthLabelZH)
		if !fp.hasCJK {
			revLabel = monthStr + " Historical Review"
		}
		revW := measureText(smallFace, revLabel)
		drawText(img, smallFace, revLabel, int(plotL)+10, int(plotT)+19, color.NRGBA{134, 132, 126, 255})
		placed = append(placed, rectBox{plotL + 4, plotT + 2, plotL + float64(revW) + 18, plotT + 28})
	}

	// 4. Draw real market price curve + silky vertical-gradient area fill + latest close dot.
	priceByDate := map[string]float64{}
	var lastVal float64
	var lastX, lastY float64
	if len(pts) > 0 {
		poly := make([]fpt, 0, len(pts))
		minPolyY := plotB
		for _, pt := range pts {
			x := xOfDate(pt.Date)
			y := yOfVal(pt.Close)
			if y < minPolyY {
				minPolyY = y
			}
			poly = append(poly, fpt{x, y})
			priceByDate[pt.Date] = pt.Close
		}
		lastVal = pts[len(pts)-1].Close
		lastX, lastY = poly[len(poly)-1].x, poly[len(poly)-1].y

		// Silky vertical-gradient area fill fading smoothly to pure paper at plotB.
		area := make([]fpt, 0, len(poly)+2)
		area = append(area, fpt{poly[0].x, plotB})
		area = append(area, poly...)
		area = append(area, fpt{poly[len(poly)-1].x, plotB})
		fillAreaGradient(img, area, spec.FillColor, minPolyY, plotB)

		// Refined anti-aliased main real price line.
		for i := 1; i < len(poly); i++ {
			drawLine(img, poly[i-1].x, poly[i-1].y, poly[i].x, poly[i].y, 2.6, spec.LineColor)
		}

		if !isPastMonth {
			// Subtle horizontal dashed baseline from latest close into future zone.
			drawDashedLine(img, lastX, lastY, plotR, lastY, 1.1, 5, 6, color.NRGBA{spec.LineColor.R, spec.LineColor.G, spec.LineColor.B, 85})

			// Subtle projected direction drift line through future events so arrows visually guide the trajectory.
			projPts := []fpt{{lastX, lastY}}
			cumDrift := 0.0
			stepScale := span * 0.070 // gentle visual drift per 1.0 impact score
			for _, ae := range arrows {
				if !ae.IsFuture {
					continue
				}
				cumDrift += ae.Score * stepScale
				v := lastVal + cumDrift
				// Clamp projected line neatly within inner chart bounds.
				lo := yMin + (yMax-yMin)*0.22
				hi := yMax - (yMax-yMin)*0.22
				if v < lo {
					v = lo
				}
				if v > hi {
					v = hi
				}
				projPts = append(projPts, fpt{xOfTime(ae.Time), yOfVal(v)})
			}
			if len(projPts) > 1 {
				for i := 1; i < len(projPts); i++ {
					drawDashedLine(img, projPts[i-1].x, projPts[i-1].y, projPts[i].x, projPts[i].y, 1.9, 5, 5, color.NRGBA{spec.LineColor.R, spec.LineColor.G, spec.LineColor.B, 145})
				}
			}
		}

		// Crisp ringed dot at latest close.
		fillCircle(img, lastX, lastY, 7.5, color.NRGBA{spec.LineColor.R, spec.LineColor.G, spec.LineColor.B, 38})
		fillCircle(img, lastX, lastY, 5.2, color.NRGBA{252, 251, 249, 255})
		fillCircle(img, lastX, lastY, 3.8, spec.LineColor)
		// Latest close badge placed cleanly to the LEFT of today's divider so it never clashes with today's arrow.
		latestLbl := formatAxisValue(lastVal, spec)
		badgeW := float64(measureText(smallFace, latestLbl) + 14)
		badgeH := 24.0
		bx := lastX - badgeW - 12
		by := lastY - badgeH/2
		if bx < plotL+4 {
			bx = plotL + 4
		}
		if by < plotT+6 {
			by = plotT + 6
		}
		if by+badgeH > plotB-6 {
			by = plotB - 6 - badgeH
		}
		drawPill(img, smallFace, latestLbl, int(bx), int(by),
			spec.LineColor, spec.LineColor, color.NRGBA{252, 251, 249, 255})
		placed = append(placed, rectBox{bx, by, bx + badgeW, by + badgeH})
	} else {
		noData := "正在拉取实盘收盘数据，请点击「立即同步日历」刷新"
		if !fp.hasCJK {
			noData = "Market data syncing..."
		}
		drawTextCenter(img, subFace, noData, W/2, int((plotT+plotB)/2), axisTextCol)
	}

	// Helper to find the Y anchor on the curve for any event date.
	anchorYForDate := func(ds string, isFuture bool, futureY map[string]float64) float64 {
		if isFuture {
			if y, ok := futureY[ds]; ok {
				return y
			}
			return lastY
		}
		if v, ok := priceByDate[ds]; ok {
			return yOfVal(v)
		}
		// Nearest prior trading close.
		bestV := lastVal
		for _, pt := range pts {
			if pt.Date <= ds {
				bestV = pt.Close
			} else {
				break
			}
		}
		if bestV > 0 {
			return yOfVal(bestV)
		}
		return (plotT + plotB) / 2
	}

	// Recompute future anchor Y along projected curve so arrows sit directly on the dashed trajectory!
	futureAnchorY := map[string]float64{}
	if len(pts) > 0 {
		cum := 0.0
		stepScale := span * 0.070
		lo := yMin + (yMax-yMin)*0.22
		hi := yMax - (yMax-yMin)*0.22
		for _, ae := range arrows {
			if !ae.IsFuture {
				continue
			}
			// Anchor arrow tail at level BEFORE this event nudges it, pointing toward the nudge!
			startV := lastVal + cum
			if startV < lo {
				startV = lo
			}
			if startV > hi {
				startV = hi
			}
			futureAnchorY[ae.Date] = yOfVal(startV)
			cum += ae.Score * stepScale
		}
	}

	// 5. Draw directional macro impact ARROWS (Pass 1) and collision-avoided callout pills (Pass 2)!
	// Restrained institutional editorial palette: deep vermilion rose & calm pine jade.
	redUp := color.NRGBA{184, 50, 50, 255}
	redBg := color.NRGBA{253, 245, 244, 248}
	redBd := color.NRGBA{228, 178, 174, 255}
	greenDn := color.NRGBA{30, 111, 92, 255}
	greenBg := color.NRGBA{242, 249, 246, 248}
	greenBd := color.NRGBA{166, 208, 196, 255}

	type renderedArrow struct {
		ae            arrowEvent
		x, baseY, tip float64
		up            bool
		col, bg, bd   color.NRGBA
		tag           string
		pillW, pillH  float64
	}
	rendered := make([]renderedArrow, 0, len(arrows))
	arrowShafts := make([]rectBox, 0, len(arrows))

	for _, ae := range arrows {
		x := xOfTime(ae.Time)
		baseY := anchorYForDate(ae.Date, ae.IsFuture, futureAnchorY)
		up := ae.Score > 0
		mag := math.Abs(ae.Score)
		arrowLen := 42.0 + math.Min(mag, 3.5)*14.0 // 45px .. 91px

		col, bg, bd := redUp, redBg, redBd
		dirGlyph := "▲"
		if !up {
			col, bg, bd = greenDn, greenBg, greenBd
			dirGlyph = "▼"
		}
		if !fp.hasCJK {
			dirGlyph = "+"
			if !up {
				dirGlyph = "-"
			}
		}

		tipY := baseY - arrowLen
		if !up {
			tipY = baseY + arrowLen
		}
		// Keep arrow tip cleanly inside plot box with room for pills above/below.
		if tipY < plotT+38 {
			tipY = plotT + 38
		}
		if tipY > plotB-38 {
			tipY = plotB - 38
		}

		// Anchor dot + sleek anti-aliased vector arrow.
		fillCircle(img, x, baseY, 3.6, col)
		drawArrow(img, x, baseY, x, tipY, 2.7, 9.8, col)

		arrowShafts = append(arrowShafts, rectBox{
			x1: x - 7,
			y1: math.Min(baseY, tipY) - 4,
			x2: x + 7,
			y2: math.Max(baseY, tipY) + 4,
		})

		shortName := shortArrowLabel(ae.Title, fp.hasCJK)
		tag := fmt.Sprintf("%s %s %s%s", ae.Date[5:7]+"/"+ae.Date[8:10], shortName, dirGlyph, signedScore(ae.Score))
		if spec.InverseYield {
			if up {
				tag = fmt.Sprintf("%s %s ▲推高利率", ae.Date[5:7]+"/"+ae.Date[8:10], shortName)
			} else {
				tag = fmt.Sprintf("%s %s ▼压低利率", ae.Date[5:7]+"/"+ae.Date[8:10], shortName)
			}
			if !fp.hasCJK {
				tag = fmt.Sprintf("%s %s %s", ae.Date[5:7]+"/"+ae.Date[8:10], shortName, signedScore(ae.Score))
			}
		}

		tw := measureText(labelFace, tag)
		rendered = append(rendered, renderedArrow{
			ae:    ae,
			x:     x,
			baseY: baseY,
			tip:   tipY,
			up:    up,
			col:   col,
			bg:    bg,
			bd:    bd,
			tag:   tag,
			pillW: float64(tw) + 16.0,
			pillH: 24.0,
		})
	}

	boxesOverlap := func(a, b rectBox, padX, padY float64) bool {
		return a.x1 < b.x2+padX && a.x2+padX > b.x1 && a.y1 < b.y2+padY && a.y2+padY > b.y1
	}
	overlapsAnyPlaced := func(b rectBox) bool {
		for _, p := range placed {
			if boxesOverlap(b, p, 8, 6) {
				return true
			}
		}
		return false
	}
	shaftCrossings := func(b rectBox) int {
		n := 0
		for _, s := range arrowShafts {
			if boxesOverlap(b, s, 2, 2) {
				n++
			}
		}
		return n
	}

	// Pass 2: place every pill via 2D candidate grid search (zero pill overlaps, strongly avoiding arrow shafts).
	type placedPill struct {
		ra   renderedArrow
		x, y float64
	}
	pills := make([]placedPill, 0, len(rendered))
	dxCandidates := []float64{0, -45, 45, -90, 90, -140, 140, -195, 195, -250}
	for _, ra := range rendered {
		prefX := math.Max(plotL+6, math.Min(plotR-6-ra.pillW, ra.x-ra.pillW/2))
		prefY := ra.tip - ra.pillH - 8
		if !ra.up {
			prefY = ra.tip + 8
		}

		bestFound := false
		bestCost := math.MaxFloat64
		bestX, bestY := prefX, math.Max(plotT+6, math.Min(plotB-6-ra.pillH, prefY))

		// Build vertical candidate lanes spanning the plot, starting near prefY in preferred direction.
		yCandidates := make([]float64, 0, 18)
		dir := -1.0
		if !ra.up {
			dir = 1.0
		}
		for k := 0; k < 10; k++ {
			y := prefY + dir*float64(k)*30.0
			if y >= plotT+6 && y+ra.pillH <= plotB-6 {
				yCandidates = append(yCandidates, y)
			}
		}
		for k := 1; k < 10; k++ {
			y := prefY - dir*float64(k)*30.0
			if y >= plotT+6 && y+ra.pillH <= plotB-6 {
				yCandidates = append(yCandidates, y)
			}
		}
		// Fallback uniform lanes across full plot height.
		for y := plotT + 8; y+ra.pillH <= plotB-8; y += 30.0 {
			yCandidates = append(yCandidates, y)
		}

		for _, cy := range yCandidates {
			for _, dx := range dxCandidates {
				cx := math.Max(plotL+6, math.Min(plotR-6-ra.pillW, prefX+dx))
				box := rectBox{cx, cy, cx + ra.pillW, cy + ra.pillH}
				if overlapsAnyPlaced(box) {
					continue
				}
				// Prefer staying on the correct side of the arrow tip, close to tip, and off arrow shafts.
				cost := math.Abs((cx+ra.pillW/2)-ra.x)*1.15 + math.Abs(cy-prefY)*1.4
				if ra.up && cy+ra.pillH > ra.tip {
					cost += 160
				}
				if !ra.up && cy < ra.tip {
					cost += 160
				}
				cost += float64(shaftCrossings(box)) * 220.0
				if cost < bestCost {
					bestCost = cost
					bestX, bestY = cx, cy
					bestFound = true
				}
			}
		}
		if bestFound {
			placed = append(placed, rectBox{bestX, bestY, bestX + ra.pillW, bestY + ra.pillH})
		} else {
			placed = append(placed, rectBox{bestX, bestY, bestX + ra.pillW, bestY + ra.pillH})
		}
		pills = append(pills, placedPill{ra: ra, x: bestX, y: bestY})
	}
	// Draw leader lines first, then draw all callout pills on top so no dashed line ever cuts across pill text.
	for _, pp := range pills {
		pillCenterX := pp.x + pp.ra.pillW/2
		pillEdgeY := pp.y + pp.ra.pillH
		if pp.y > pp.ra.tip {
			pillEdgeY = pp.y
		}
		if math.Abs(pillEdgeY-pp.ra.tip) > 9 || math.Abs(pillCenterX-pp.ra.x) > 14 {
			drawDashedLine(img, pp.ra.x, pp.ra.tip, pillCenterX, pillEdgeY, 1.2, 3, 3, color.NRGBA{pp.ra.bd.R, pp.ra.bd.G, pp.ra.bd.B, 195})
		}
	}
	for _, pp := range pills {
		drawPill(img, labelFace, pp.ra.tag, int(pp.x), int(pp.y), pp.ra.bg, pp.ra.bd, pp.ra.col)
	}

	// 6. X-axis date ticks (evenly spaced + today tick).
	xTicks := 7
	for i := 0; i <= xTicks; i++ {
		t := minT.Add(time.Duration(float64(maxT.Sub(minT)) * float64(i) / float64(xTicks)))
		x := xOfTime(t)
		drawLine(img, x, plotB, x, plotB+6, 1.1, color.NRGBA{186, 182, 174, 255})
		drawTextCenter(img, axisFace, t.Format("01/02"), int(x), int(plotB)+22, axisTextCol)
	}
	// Highlight "今天" pill on top of today divider (only when today falls inside the timeline).
	if !isPastMonth {
		todayLbl := "今天 " + todayStart.Format("01/02")
		if !fp.hasCJK {
			todayLbl = "Today " + todayStart.Format("01/02")
		}
		tw := measureText(smallFace, todayLbl)
		drawPill(img, smallFace, todayLbl, int(todayX)-tw/2-8, int(plotT)-28,
			color.NRGBA{246, 244, 240, 255}, color.NRGBA{196, 192, 184, 255}, color.NRGBA{72, 76, 84, 255})
	}

	// 7. Header title, live/month-end price, change badge, and cross-market gold/bond reference.
	headTitle := fmt.Sprintf("%s (%s)", spec.Title, spec.Symbol)
	if isPastMonth && monthLabelZH != "" {
		headTitle = fmt.Sprintf("%s · %s", spec.Title, monthLabelZH)
	} else if isFutureMonth && monthLabelZH != "" {
		headTitle = fmt.Sprintf("%s · %s前瞻", spec.Title, monthLabelZH)
	}
	if !fp.hasCJK {
		headTitle = fmt.Sprintf("%s (%s)", spec.ENFallback, spec.Symbol)
	}
	drawText(img, titleFace, headTitle, 28, 42, color.NRGBA{28, 30, 33, 255})

	headerVal := ms.Latest
	headerChg := ms.ChangePct
	chgPrefix := ""
	if isPastMonth && len(pts) >= 2 {
		headerVal = pts[len(pts)-1].Close
		firstClose := pts[0].Close
		if firstClose > 0 {
			headerChg = (headerVal - firstClose) / firstClose * 100
		}
		if fp.hasCJK {
			chgPrefix = "月度 "
		}
	}
	if headerVal > 0 {
		priceText := formatAxisValue(headerVal, spec)
		tx := 28 + measureText(titleFace, headTitle) + 18
		drawText(img, titleFace, priceText, tx, 42, spec.LineColor)
		chgStr := chgPrefix + signedPct(headerChg)
		chgBg, chgBd, chgFg := redBg, redBd, redUp
		if headerChg < 0 {
			chgBg, chgBd, chgFg = greenBg, greenBd, greenDn
		}
		drawPill(img, labelFace, chgStr, tx+measureText(titleFace, priceText)+12, 20, chgBg, chgBd, chgFg)
	}

	// Right-aligned cross-reference strip (always shows live Gold & 10Y Treasury Yield context!).
	refs := make([]string, 0, 3)
	if g, ok := d.Markets[marketGold]; ok && g.Latest > 0 && spec.Key != marketGold {
		refs = append(refs, fmt.Sprintf("金价 $%.1f (%s)", g.Latest, signedPct(g.ChangePct)))
	}
	if y, ok := d.Markets[marketUS10Y]; ok && y.Latest > 0 && spec.Key != marketUS10Y {
		refs = append(refs, fmt.Sprintf("10Y美债 %.2f%%", y.Latest))
	}
	if bd, ok := d.Markets[marketUSBond]; ok && bd.Latest > 0 && spec.Key == marketUS10Y {
		refs = append(refs, fmt.Sprintf("美债ETF TLT $%.2f (%s)", bd.Latest, signedPct(bd.ChangePct)))
	}
	if len(refs) > 0 && fp.hasCJK {
		drawTextRight(img, subFace, strings.Join(refs, "  ·  "), W-28, 38, color.NRGBA{96, 102, 112, 255})
	}

	// Subtitle explaining exact Y-axis & arrow semantics.
	subText := fmt.Sprintf("纵坐标为 %s 真实标线；左侧叠加已落地历史事件，右侧叠加未来催化（红▲利好 / 绿▼利空）", spec.Title)
	if spec.InverseYield {
		subText = "纵坐标为 10Y 美债真实收益率(%)；红▲ = 推高收益率(利空美债/压制港股)，绿▼ = 压低收益率(利好美债)"
	}
	if isPastMonth {
		subText = fmt.Sprintf("%s历史复盘：纵坐标为 %s 当月真实收盘标线，箭头标注已落地宏观事件的实际多空冲击", monthLabelZH, spec.Title)
		if spec.InverseYield {
			subText = fmt.Sprintf("%s历史复盘：纵坐标为 10Y 美债当月真实收益率(%%)，红▲推高利率 / 绿▼压低利率", monthLabelZH)
		}
	}
	if !fp.hasCJK {
		subText = "Y-axis: actual benchmark close | Red UP / Green DOWN arrows: macro event directional impact"
	}
	drawText(img, subFace, subText, 28, 68, color.NRGBA{107, 114, 128, 255})

	// Bottom legend bar.
	footerText := "数据来源：Yahoo Finance 实盘收盘 + 华尔街见闻历史/未来宏观日历 + 美联储官方 RSS + 自定义催化（点击全屏放大）"
	if !fp.hasCJK {
		footerText = "Sources: Yahoo Finance + WallstreetCN Macro Calendar + Fed RSS + Custom Catalysts"
	}
	drawText(img, smallFace, footerText, 28, H-16, color.NRGBA{156, 160, 168, 255})

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// selectArrowEventsSplit aggregates events by date and picks balanced, well-spaced historical (left) & upcoming (right) arrows.
func selectArrowEventsSplit(events []Event, marketKey, startStr, endStr, todayStr string, maxHist, maxFut int, loc *time.Location) []arrowEvent {
	type bucket struct {
		date      string
		sumScore  float64
		topAbs    float64
		topTitle  string
		pinned    bool
		hasActual bool
	}
	byDate := map[string]*bucket{}
	for _, ev := range events {
		if ev.Archived || ev.Muted || ev.Date < startStr || ev.Date > endStr {
			continue
		}
		a := assessEventImpact(ev)
		sc := a.ScoreFor(marketKey)
		if math.Abs(sc) < 0.25 {
			continue
		}
		b, ok := byDate[ev.Date]
		if !ok {
			b = &bucket{date: ev.Date}
			byDate[ev.Date] = b
		}
		b.sumScore += sc
		if ev.Pinned {
			b.pinned = true
		}
		if ev.hasActual() {
			b.hasActual = true
		}
		if math.Abs(sc) > b.topAbs || (math.Abs(sc) == b.topAbs && (ev.Pinned || ev.hasActual())) {
			b.topAbs = math.Abs(sc)
			b.topTitle = ev.Title
		}
	}

	var histPool, futPool []arrowEvent
	for _, b := range byDate {
		if math.Abs(b.sumScore) < 0.35 {
			continue
		}
		t, err := time.ParseInLocation("2006-01-02", b.date, loc)
		if err != nil {
			continue
		}
		ae := arrowEvent{
			Date:      b.date,
			Time:      t,
			Title:     b.topTitle,
			Score:     round1(math.Max(-4.5, math.Min(4.5, b.sumScore))),
			IsFuture:  b.date > todayStr,
			HasActual: b.hasActual,
			Pinned:    b.pinned,
		}
		if ae.IsFuture {
			futPool = append(futPool, ae)
		} else {
			histPool = append(histPool, ae)
		}
	}

	pickSpaced := func(pool []arrowEvent, limit int, minGapDays int) []arrowEvent {
		if limit <= 0 || len(pool) == 0 {
			return nil
		}
		sort.SliceStable(pool, func(i, j int) bool {
			si := math.Abs(pool[i].Score)
			sj := math.Abs(pool[j].Score)
			if pool[i].Pinned {
				si += 0.35
			}
			if pool[j].Pinned {
				sj += 0.35
			}
			if pool[i].HasActual {
				si += 0.20
			}
			if pool[j].HasActual {
				sj += 0.20
			}
			if si != sj {
				return si > sj
			}
			return pool[i].Date < pool[j].Date
		})
		picked := make([]arrowEvent, 0, min(limit, len(pool)))
		used := map[string]bool{}
		// Pass 1: enforce minimum day gap so arrows spread evenly across the curve.
		for _, cand := range pool {
			if len(picked) >= limit {
				break
			}
			tooClose := false
			for _, ex := range picked {
				gap := math.Abs(cand.Time.Sub(ex.Time).Hours()) / 24.0
				if gap < float64(minGapDays) {
					tooClose = true
					break
				}
			}
			if tooClose {
				continue
			}
			picked = append(picked, cand)
			used[cand.Date] = true
		}
		// Pass 2: relax spacing if we still have room and strong remaining events.
		for _, cand := range pool {
			if len(picked) >= limit {
				break
			}
			if used[cand.Date] {
				continue
			}
			picked = append(picked, cand)
			used[cand.Date] = true
		}
		return picked
	}

	histGap := 3
	if maxHist >= 8 {
		histGap = 2
	}
	selected := append(pickSpaced(histPool, maxHist, histGap), pickSpaced(futPool, maxFut, 1)...)
	sort.SliceStable(selected, func(i, j int) bool {
		return selected[i].Date < selected[j].Date
	})
	return selected
}

func shortArrowLabel(title string, hasCJK bool) string {
	t := strings.TrimSpace(title)
	tl := strings.ToLower(t)
	if !hasCJK {
		switch {
		case strings.Contains(tl, "fomc") || strings.Contains(tl, "美联储"):
			return "FOMC"
		case strings.Contains(tl, "非农") || strings.Contains(tl, "payroll"):
			return "NFP"
		case strings.Contains(tl, "cpi"):
			return "CPI"
		case strings.Contains(tl, "pce") || strings.Contains(t, "个人消费支出"):
			return "PCE"
		case strings.Contains(tl, "ppi"):
			return "PPI"
		case strings.Contains(tl, "ism"):
			return "ISM"
		case strings.Contains(tl, "adp"):
			return "ADP"
		case strings.Contains(t, "拨款"):
			return "Fiscal"
		case strings.Contains(tl, "关税") || strings.Contains(tl, "tariff"):
			return "Tariff"
		case strings.Contains(t, "经济工作"):
			return "CEWC"
		case strings.Contains(t, "恒生科技"):
			return "HSTECH"
		case strings.Contains(t, "欧洲央行"):
			return "ECB"
		default:
			return "Macro"
		}
	}
	switch {
	case strings.Contains(tl, "fomc") && strings.Contains(t, "利率"):
		return "FOMC决议"
	case strings.Contains(tl, "minutes") || strings.Contains(t, "纪要"):
		return "美联储纪要"
	case strings.Contains(tl, "fomc"):
		return "FOMC会议"
	case strings.Contains(t, "罢免美联储理事"):
		return "美联储理事听证"
	case strings.Contains(t, "非农单位劳动力") || strings.Contains(t, "非农生产力"):
		return "非农劳动力成本"
	case strings.Contains(t, "非农就业"):
		return "美国非农"
	case strings.Contains(tl, "adp"):
		return "ADP就业"
	case strings.Contains(t, "失业金") || strings.Contains(t, "失业救济"):
		return "初请失业金"
	case strings.Contains(tl, "核心pce") || (strings.Contains(t, "核心") && strings.Contains(t, "个人消费支出")):
		return "核心PCE"
	case strings.Contains(tl, "pce") || strings.Contains(t, "个人消费支出"):
		return "美国PCE"
	case strings.Contains(tl, "核心cpi"):
		return "核心CPI"
	case strings.Contains(tl, "cpi"):
		return "CPI通胀"
	case strings.Contains(tl, "核心ppi"):
		return "核心PPI"
	case strings.Contains(tl, "ppi"):
		return "PPI数据"
	case strings.Contains(tl, "ism") && strings.Contains(t, "制造业"):
		return "ISM制造业"
	case strings.Contains(tl, "ism") && strings.Contains(t, "非制造业"):
		return "ISM服务业"
	case strings.Contains(t, "政府拨款到期"):
		return "美政府拨款"
	case strings.Contains(t, "多晶硅") && strings.Contains(t, "关税"):
		return "多晶硅关税"
	case strings.Contains(t, "关税"):
		return "关税政策"
	case strings.Contains(t, "中央经济工作会议"):
		return "经济工作会"
	case strings.Contains(t, "国际经济组织"):
		return "1+10经济对话"
	case strings.Contains(t, "恒生科技指数"):
		return "恒科扩容"
	case strings.Contains(t, "欧洲央行"):
		return "欧央行利率"
	case strings.Contains(t, "出口退税"):
		return "出口退税调整"
	case strings.Contains(t, "通宵交易"):
		return "美股23h交易"
	case strings.Contains(tl, "lpr") || strings.Contains(t, "贷款市场报价"):
		return "中国LPR报价"
	case strings.Contains(t, "社会消费品零售"):
		return "中国社零"
	case strings.Contains(t, "房地产开发投资"):
		return "地产投资"
	case strings.Contains(t, "中期选举"):
		return "美中期选举"
	case strings.Contains(t, "互换便利"):
		return "央行互换便利"
	case strings.Contains(t, "支持资本市场"):
		return "资本市场政策"
	case strings.Contains(t, "制造业pmi") || strings.Contains(tl, "制造业pmi"):
		return "制造业PMI"
	case strings.Contains(t, "非制造业pmi") || strings.Contains(t, "服务业pmi"):
		return "服务业PMI"
	case strings.Contains(t, "零售销售"):
		return "美零售销售"
	case strings.Contains(t, "耐用品订单"):
		return "美耐用品订单"
	case strings.Contains(t, "密歇根") && strings.Contains(t, "通胀"):
		return "密歇根通胀预期"
	case strings.Contains(t, "密歇根"):
		return "密歇根信心"
	case strings.Contains(t, "失业率"):
		return "美国失业率"
	case strings.Contains(tl, "gdp"):
		return "GDP数据"
	case strings.Contains(t, "工业增加值"):
		return "中国工业"
	case strings.Contains(t, "社融") || strings.Contains(t, "社会融资"):
		return "中国社融"
	case strings.Contains(t, "英伟达"):
		return "英伟达财报"
	case strings.Contains(t, "苹果") && strings.Contains(t, "财报"):
		return "苹果财报"
	case strings.Contains(t, "进博会"):
		return "上海进博会"
	case strings.Contains(t, "台积电"):
		return "台积电营收"
	case strings.Contains(t, "鸿海"):
		return "鸿海营收"
	case strings.Contains(t, "黄仁勋"):
		return "黄仁勋演讲"
	default:
		return shortCalendarHeadline(t)
	}
}

func formatAxisValue(v float64, spec chartThemeSpec) string {
	switch spec.Decimals {
	case 0:
		return fmt.Sprintf("%.0f%s", v, spec.Unit)
	case 1:
		return fmt.Sprintf("%.1f%s", v, spec.Unit)
	default:
		return fmt.Sprintf("%.2f%s", v, spec.Unit)
	}
}

// --- Pure-Go Anti-Aliased Vector Drawing Primitives ---

type fpt struct{ x, y float64 }

func fillRect(img *image.RGBA, x1, y1, x2, y2 int, c color.NRGBA) {
	r := image.Rect(x1, y1, x2, y2).Intersect(img.Bounds())
	draw.Draw(img, r, &image.Uniform{c}, image.Point{}, draw.Over)
}

func fillPolygon(img *image.RGBA, pts []fpt, c color.NRGBA) {
	if len(pts) < 3 {
		return
	}
	b := img.Bounds()
	minX, maxX := pts[0].x, pts[0].x
	minY, maxY := pts[0].y, pts[0].y
	for _, p := range pts[1:] {
		if p.x < minX {
			minX = p.x
		}
		if p.x > maxX {
			maxX = p.x
		}
		if p.y < minY {
			minY = p.y
		}
		if p.y > maxY {
			maxY = p.y
		}
	}
	ix0 := max(b.Min.X, int(math.Floor(minX))-1)
	iy0 := max(b.Min.Y, int(math.Floor(minY))-1)
	ix1 := min(b.Max.X, int(math.Ceil(maxX))+1)
	iy1 := min(b.Max.Y, int(math.Ceil(maxY))+1)
	if ix1 <= ix0 || iy1 <= iy0 {
		return
	}
	sub := image.Rect(ix0, iy0, ix1, iy1)
	r := vector.NewRasterizer(sub.Dx(), sub.Dy())
	r.MoveTo(float32(pts[0].x-float64(ix0)), float32(pts[0].y-float64(iy0)))
	for i := 1; i < len(pts); i++ {
		r.LineTo(float32(pts[i].x-float64(ix0)), float32(pts[i].y-float64(iy0)))
	}
	r.ClosePath()
	r.Draw(img, sub, &image.Uniform{c}, image.Point{})
}

// fillAreaGradient fills a closed area polygon with a smooth vertical alpha gradient fading from c.A at topY down to 0 at botY.
func fillAreaGradient(img *image.RGBA, pts []fpt, c color.NRGBA, topY, botY float64) {
	if len(pts) < 3 || c.A == 0 {
		return
	}
	b := img.Bounds()
	minX, maxX := pts[0].x, pts[0].x
	minY, maxY := pts[0].y, pts[0].y
	for _, p := range pts[1:] {
		if p.x < minX {
			minX = p.x
		}
		if p.x > maxX {
			maxX = p.x
		}
		if p.y < minY {
			minY = p.y
		}
		if p.y > maxY {
			maxY = p.y
		}
	}
	ix0 := max(b.Min.X, int(math.Floor(minX))-1)
	iy0 := max(b.Min.Y, int(math.Floor(minY))-1)
	ix1 := min(b.Max.X, int(math.Ceil(maxX))+1)
	iy1 := min(b.Max.Y, int(math.Ceil(maxY))+1)
	if ix1 <= ix0 || iy1 <= iy0 {
		return
	}
	w, h := ix1-ix0, iy1-iy0
	mask := image.NewAlpha(image.Rect(0, 0, w, h))
	r := vector.NewRasterizer(w, h)
	r.MoveTo(float32(pts[0].x-float64(ix0)), float32(pts[0].y-float64(iy0)))
	for i := 1; i < len(pts); i++ {
		r.LineTo(float32(pts[i].x-float64(ix0)), float32(pts[i].y-float64(iy0)))
	}
	r.ClosePath()
	r.Draw(mask, mask.Bounds(), image.Opaque, image.Point{})

	spanY := math.Max(1.0, botY-topY)
	sr, sg, sb := float64(c.R), float64(c.G), float64(c.B)
	baseAlpha := float64(c.A) / 255.0
	for dy := 0; dy < h; dy++ {
		y := iy0 + dy
		t := 1.0 - (float64(y)-topY)/spanY
		if t <= 0 {
			continue
		}
		if t > 1 {
			t = 1
		}
		rowAlpha := baseAlpha * math.Pow(t, 1.35)
		rowOff := dy * mask.Stride
		dstRow := (y-img.Rect.Min.Y)*img.Stride + (ix0-img.Rect.Min.X)*4
		for dx := 0; dx < w; dx++ {
			ma := mask.Pix[rowOff+dx]
			if ma == 0 {
				continue
			}
			a := rowAlpha * (float64(ma) / 255.0)
			if a <= 0.001 {
				continue
			}
			inv := 1.0 - a
			p := dstRow + dx*4
			img.Pix[p+0] = uint8(math.Min(255, float64(img.Pix[p+0])*inv+sr*a+0.5))
			img.Pix[p+1] = uint8(math.Min(255, float64(img.Pix[p+1])*inv+sg*a+0.5))
			img.Pix[p+2] = uint8(math.Min(255, float64(img.Pix[p+2])*inv+sb*a+0.5))
		}
	}
}

func drawLine(img *image.RGBA, x1, y1, x2, y2, width float64, c color.NRGBA) {
	// Fast path for crisp axis-aligned lines (gridlines, axes, vertical arrow shafts).
	if math.Abs(y1-y2) < 0.01 {
		hw := math.Max(1, math.Round(width)) / 2
		if x1 > x2 {
			x1, x2 = x2, x1
		}
		fillRect(img, int(math.Round(x1)), int(math.Round(y1-hw)), int(math.Round(x2))+1, int(math.Round(y1+hw))+1, c)
		return
	}
	if math.Abs(x1-x2) < 0.01 {
		hw := math.Max(1, math.Round(width)) / 2
		if y1 > y2 {
			y1, y2 = y2, y1
		}
		fillRect(img, int(math.Round(x1-hw)), int(math.Round(y1)), int(math.Round(x1+hw))+1, int(math.Round(y2))+1, c)
		return
	}
	dx, dy := x2-x1, y2-y1
	length := math.Hypot(dx, dy)
	if length < 0.001 {
		return
	}
	nx, ny := -dy/length*(width/2), dx/length*(width/2)
	fillPolygon(img, []fpt{
		{x1 + nx, y1 + ny},
		{x2 + nx, y2 + ny},
		{x2 - nx, y2 - ny},
		{x1 - nx, y1 - ny},
	}, c)
}

func drawDashedLine(img *image.RGBA, x1, y1, x2, y2, width, dash, gap float64, c color.NRGBA) {
	dx, dy := x2-x1, y2-y1
	total := math.Hypot(dx, dy)
	if total < 0.5 {
		return
	}
	ux, uy := dx/total, dy/total
	pos := 0.0
	for pos < total {
		end := math.Min(pos+dash, total)
		drawLine(img, x1+ux*pos, y1+uy*pos, x1+ux*end, y1+uy*end, width, c)
		pos = end + gap
	}
}

func drawArrow(img *image.RGBA, x1, y1, x2, y2, width, headSize float64, c color.NRGBA) {
	dx, dy := x2-x1, y2-y1
	length := math.Hypot(dx, dy)
	if length < headSize {
		return
	}
	ux, uy := dx/length, dy/length
	shaftEndX := x2 - ux*(headSize*0.85)
	shaftEndY := y2 - uy*(headSize*0.85)
	drawLine(img, x1, y1, shaftEndX, shaftEndY, width, c)

	nx, ny := -uy*(headSize*0.58), ux*(headSize*0.58)
	baseX := x2 - ux*headSize
	baseY := y2 - uy*headSize
	fillPolygon(img, []fpt{
		{x2, y2},
		{baseX + nx, baseY + ny},
		{baseX - nx, baseY - ny},
	}, c)
}

func fillCircle(img *image.RGBA, cx, cy, rad float64, c color.NRGBA) {
	const segs = 20
	pts := make([]fpt, segs)
	for i := 0; i < segs; i++ {
		ang := float64(i) * 2 * math.Pi / segs
		pts[i] = fpt{cx + math.Cos(ang)*rad, cy + math.Sin(ang)*rad}
	}
	fillPolygon(img, pts, c)
}

func drawPill(img *image.RGBA, face font.Face, text string, x, y int, bg, border, fg color.NRGBA) {
	tw := measureText(face, text)
	w := tw + 14
	h := 24
	if x < 4 {
		x = 4
	}
	if x+w > img.Bounds().Dx()-4 {
		x = img.Bounds().Dx() - 4 - w
	}
	if y < 4 {
		y = 4
	}
	if y+h > img.Bounds().Dy()-4 {
		y = img.Bounds().Dy() - 4 - h
	}
	fillRoundedRect(img, float64(x), float64(y), float64(w), float64(h), 7, border)
	fillRoundedRect(img, float64(x+1), float64(y+1), float64(w-2), float64(h-2), 6, bg)
	drawText(img, face, text, x+7, y+17, fg)
}

func fillRoundedRect(img *image.RGBA, x, y, w, h, r float64, c color.NRGBA) {
	if r > w/2 {
		r = w / 2
	}
	if r > h/2 {
		r = h / 2
	}
	const arcSegs = 4
	pts := make([]fpt, 0, (arcSegs+1)*4)
	addArc := func(cx, cy, startAng, endAng float64) {
		for i := 0; i <= arcSegs; i++ {
			a := startAng + (endAng-startAng)*float64(i)/arcSegs
			pts = append(pts, fpt{cx + math.Cos(a)*r, cy + math.Sin(a)*r})
		}
	}
	// Top-right, bottom-right, bottom-left, top-left (clockwise in screen coords).
	addArc(x+w-r, y+r, -math.Pi/2, 0)
	addArc(x+w-r, y+h-r, 0, math.Pi/2)
	addArc(x+r, y+h-r, math.Pi/2, math.Pi)
	addArc(x+r, y+r, math.Pi, 3*math.Pi/2)
	fillPolygon(img, pts, c)
}

func measureText(face font.Face, text string) int {
	if face == nil {
		return len([]rune(text)) * 8
	}
	return font.MeasureString(face, text).Ceil()
}

func drawText(img *image.RGBA, face font.Face, text string, x, y int, c color.NRGBA) {
	if face == nil || text == "" {
		return
	}
	d := &font.Drawer{
		Dst:  img,
		Src:  image.NewUniform(c),
		Face: face,
		Dot:  fixed.P(x, y),
	}
	d.DrawString(text)
}

func drawTextRight(img *image.RGBA, face font.Face, text string, rightX, y int, c color.NRGBA) {
	w := measureText(face, text)
	drawText(img, face, text, rightX-w, y, c)
}

func drawTextCenter(img *image.RGBA, face font.Face, text string, centerX, y int, c color.NRGBA) {
	w := measureText(face, text)
	drawText(img, face, text, centerX-w/2, y, c)
}
