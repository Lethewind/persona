package rig

// Streaming viseme analysis.
//
// It turns the reply's int16 PCM into one mouth shape per video frame using a
// 10 ms activity gate, a 1024-point FFT, band-limited autocorrelation, LPC
// formants with gonum/mat eigenvalues, Gaussian vowel classes, closure and
// nasality cues, and hysteretic temporal smoothing. The slow speaker
// adaptation survives ResetReply; per-reply state does not.

import (
	"math"
	"sort"

	"gonum.org/v1/gonum/dsp/fourier"
	"gonum.org/v1/gonum/mat"
)

// VisemeFrame is the analysis of one video frame.
type VisemeFrame struct {
	Shape    string             // one of X A I U E O; X = closed
	Openness float64            // 0..1 jaw opening (eased); 0 when closed
	Level    float64            // 0..1 smoothed loudness for head motion
	Voiced   bool               // the window holds voiced speech
	F1       float64            // first formant Hz (0 when unvoiced/not found)
	F2       float64            // second formant Hz
	Scores   map[string]float64 // smoothed class scores over X A I U E O
}

const (
	vaOrder          = 12
	vaPreemph        = 0.97
	vaLagWindowHz    = 60.0
	vaF0Lo           = 80.0
	vaF0Hi           = 500.0
	vaF1Max          = 1400.0
	vaSourcePoleF0   = 2.2
	vaMinHold        = 2
	vaMargin         = 0.10
	vaScoreKeep      = 0.35
	vaCentrePriorFr  = 60.0
	vaClosureDropLo  = 11.0
	vaClosureDropHi  = 16.0
	vaClosureRefMS   = 160.0
	vaClosureFrontDB = 6.0
	vaCloseNow       = 0.8
	vaMinSpeechDB    = -50.0
	vaDBOffset       = 90.309 // 10*log10(32768^2), int16 full scale
)

var vaShapes = [6]string{"X", "A", "I", "U", "E", "O"}

// Gaussian vowel classes in speaker-normalised (log F1, log F2) space.
var vaMean = [5][2]float64{
	{+0.60, -0.10}, // A
	{-0.33, +0.47}, // I
	{-0.25, -0.33}, // U
	{+0.18, +0.29}, // E
	{+0.21, -0.36}, // O
}

var vaSD = [5][2]float64{
	{0.17, 0.16},
	{0.14, 0.12},
	{0.16, 0.38},
	{0.20, 0.13},
	{0.18, 0.20},
}

var vaLogDet = func() [5]float64 {
	var d [5]float64
	for i := range vaSD {
		d[i] = 2.0 * (math.Log(vaSD[i][0]) + math.Log(vaSD[i][1]))
	}
	return d
}()

const (
	vaPriorF0Lo = 115.0
	vaPriorF0Hi = 210.0
	vaPriorF1Lo = 390.0
	vaPriorF1Hi = 470.0
	vaPriorF2Lo = 1390.0
	vaPriorF2Hi = 1720.0
)

type vaClosureWindow struct {
	center int
	oral   float64
}

// VisemeAnalyzer is a streaming audio -> mouth shape analyzer. Not safe for
// concurrent use; call Analyze from one thread.
type VisemeAnalyzer struct {
	sampleRate int
	fps        int
	spf        int
	lead       int

	blk        int // 10 ms gate block, samples
	pastBlocks int
	nBlocks    int
	pre        int // analysis centre within the segment
	segLen     int
	halfWin    int
	win        int // Hann window length in samples

	nfft  int
	nb    int
	n12   int
	fsLpc float64

	hiBin int

	nasalBins [6]int

	lagLo int
	lagHi int

	hann    []float64
	hannPow float64
	winAC   []float64
	lagWin  []float64

	envFreqs [257]float64

	gateIdx [4]int
	gateW   [4]float64

	clWin       int
	clOff       int
	clN         int
	clRefN      int
	clHann      []float64
	clNfft      int
	clEdges     [6]int
	clNorm      float64
	clFrontNorm float64
	clRefLen    int

	fftBig *fourier.FFT
	fft12  *fourier.FFT
	fftCl  *fourier.FFT
	fftEnv *fourier.FFT

	// Slow per-session adaptation (survives ResetReply).
	floorDB   float64
	peakDB    float64
	recentMax float64
	peakN     float64
	logF0     float64
	f0N       float64
	cenSum    [2]float64
	cenN      float64

	// Per-reply fast state.
	shape   string
	held    int
	openRun int
	scores  [6]float64
	open    float64
	level   float64
	clHist  []vaClosureWindow
	clLast  int64
	prevLag int
}

// NewVisemeAnalyzer builds an analyzer. sampleRate must be >= 16000.
func NewVisemeAnalyzer(sampleRate, fps int, leadMS float64) *VisemeAnalyzer {
	if sampleRate < 16000 {
		panic("VisemeAnalyzer needs sample_rate >= 16000 (formants up to 6 kHz)")
	}
	if fps <= 0 || sampleRate/fps <= 0 {
		panic("bad fps")
	}
	sr := sampleRate
	a := &VisemeAnalyzer{sampleRate: sr, fps: fps}
	a.spf = sr / fps
	a.lead = vaRoundInt(leadMS * float64(sr) / 1000.0)

	a.blk = sr / 100
	a.pastBlocks = 5
	a.nBlocks = 7
	a.pre = a.pastBlocks*a.blk + a.blk/2
	a.segLen = a.nBlocks * a.blk
	a.halfWin = a.segLen - a.pre
	a.win = 2 * a.halfWin

	maxLag := int(math.Ceil(float64(sr) / vaF0Lo))
	a.nfft = 1 << vaCeilLog2(float64(a.win+maxLag))
	a.nb = vaRoundInt(float64(a.nfft)*6000.0/float64(sr)) + 1
	a.n12 = 2 * (a.nb - 1)
	a.fsLpc = float64(a.n12) * float64(sr) / float64(a.nfft)
	a.hiBin = vaRoundInt(float64(a.nfft) * 4000.0 / float64(sr))

	for i, hz := range [6]float64{150.0, 500.0, 600.0, 1300.0, 2500.0, 4500.0} {
		a.nasalBins[i] = vaRoundInt(float64(a.nfft) * hz / float64(sr))
	}

	a.lagLo = int(math.Floor(a.fsLpc / vaF0Hi))
	a.lagHi = int(math.Ceil(a.fsLpc / vaF0Lo))

	a.hann = vaHann(a.win)
	a.hannPow = vaDot(a.hann, a.hann)

	a.fftBig = fourier.NewFFT(a.nfft)
	a.fft12 = fourier.NewFFT(a.n12)
	a.fftEnv = fourier.NewFFT(512)

	// Normalised autocorrelation of the window itself (Boersma correction).
	hannPad := make([]float64, a.nfft)
	copy(hannPad, a.hann)
	hw := a.fftBig.Coefficients(nil, hannPad)
	hwPow := make([]float64, len(hw))
	for i, c := range hw {
		hwPow[i] = real(c)*real(c) + imag(c)*imag(c)
	}
	wr := a.vaIRFFT(hwPow[:a.nb], a.n12)
	a.winAC = make([]float64, a.lagHi-a.lagLo+1)
	for i := range a.winAC {
		a.winAC[i] = wr[a.lagLo+i] / wr[0]
	}

	a.lagWin = make([]float64, vaOrder+1)
	for l := 0; l <= vaOrder; l++ {
		x := 2 * math.Pi * vaLagWindowHz * float64(l) / a.fsLpc
		a.lagWin[l] = math.Exp(-0.5 * x * x)
	}
	a.lagWin[0] = 1.0001

	for i := 0; i < 257; i++ {
		a.envFreqs[i] = float64(i) * (a.fsLpc / 512.0)
	}

	c := a.pastBlocks
	a.gateIdx = [4]int{c - 2, c - 1, c, c + 1}
	a.gateW = [4]float64{0.1, 0.2, 0.4, 0.3}

	cw := sr / 50
	a.clWin = cw
	a.clOff = (a.segLen - cw) % a.blk
	a.clN = (a.segLen-cw)/a.blk + 1
	a.clRefN = a.clN - 2
	a.clHann = vaHann(cw)
	a.clNfft = 1 << vaCeilLog2(float64(cw))
	for i, hz := range [6]float64{80.0, 400.0, 1000.0, 1700.0, 4000.0, 8000.0} {
		a.clEdges[i] = vaRoundInt(hz * float64(a.clNfft) / float64(sr))
	}
	a.clNorm = 2.0 / (float64(a.clNfft) * vaDot(a.clHann, a.clHann))
	a.clFrontNorm = 10.0 * math.Log10(float64(a.clEdges[3]-a.clEdges[2])/
		float64(a.clEdges[4]-a.clEdges[3]))
	a.clRefLen = vaRoundInt(vaClosureRefMS * float64(sr) / 1000.0)
	a.fftCl = fourier.NewFFT(a.clNfft)

	a.floorDB = -75.0
	a.peakDB = -18.0
	a.recentMax = -120.0
	a.logF0 = math.Log(165.0)

	a.ResetReply()
	return a
}

// LookaheadSamples returns how many samples beyond frame k's slice the
// analyzer needs.
func (a *VisemeAnalyzer) LookaheadSamples() int {
	return max(0, a.spf/2+a.lead+a.halfWin-a.spf)
}

// ResetReply clears per-reply state while keeping slow adaptation.
func (a *VisemeAnalyzer) ResetReply() {
	a.shape = "X"
	a.held = vaMinHold
	a.openRun = 0
	a.scores = [6]float64{}
	a.scores[0] = 1.0
	a.open = 0.0
	a.level = 0.0
	a.clHist = nil
	a.clLast = -(1 << 62)
	a.prevLag = 0
}

// Adaptation returns the slow per-session adaptation state for diagnostics
// (dBFS, Hz).
func (a *VisemeAnalyzer) Adaptation() map[string]float64 {
	c1, c2 := a.vaCentre()
	return map[string]float64{
		"floor_db":      vaRound1(a.floorDB),
		"peak_db":       vaRound1(a.peakDB),
		"f0":            vaRound1(math.Exp(a.logF0)),
		"centre_f1":     vaRound1(math.Exp(c1)),
		"centre_f2":     vaRound1(math.Exp(c2)),
		"voiced_frames": vaRound1(a.cenN),
	}
}

// Analyze returns the viseme frame for video frame k. Missing PCM past the
// supplied slice is read as silence; final is accepted for API symmetry and
// changes nothing (zero padding handles the end of reply alike).
func (a *VisemeAnalyzer) Analyze(pcm []int16, k int, final bool) VisemeFrame {
	_ = final
	centre := k*a.spf + a.spf/2 + a.lead
	start := centre - a.pre
	seg, lo, hi := a.vaSegment(pcm, start)
	return a.vaStep(seg, start, lo, hi)
}

func (a *VisemeAnalyzer) vaSegment(pcm []int16, start int) ([]float64, int, int) {
	end := start + a.segLen
	n := len(pcm)
	out := make([]float64, a.segLen)
	if start >= 0 && end <= n {
		for i, v := range pcm[start:end] {
			out[i] = float64(v)
		}
		return out, 0, a.segLen
	}
	lo := max(start, 0)
	hi := min(end, n)
	if hi <= lo {
		return out, 0, 0
	}
	for i := lo; i < hi; i++ {
		out[i-start] = float64(pcm[i])
	}
	return out, lo - start, hi - start
}

func (a *VisemeAnalyzer) vaCentre() (float64, float64) {
	t := (a.logF0 - math.Log(vaPriorF0Lo)) / (math.Log(vaPriorF0Hi) - math.Log(vaPriorF0Lo))
	t = vaClamp01(t)
	p1 := math.Log(vaPriorF1Lo) + t*(math.Log(vaPriorF1Hi)-math.Log(vaPriorF1Lo))
	p2 := math.Log(vaPriorF2Lo) + t*(math.Log(vaPriorF2Hi)-math.Log(vaPriorF2Lo))
	n0 := vaCentrePriorFr
	d := n0 + a.cenN
	return (n0*p1 + a.cenSum[0]) / d, (n0*p2 + a.cenSum[1]) / d
}

func (a *VisemeAnalyzer) vaGate(seg []float64, lo, hi int) (float64, bool, float64) {
	blk := a.blk
	lv := make([]float64, a.nBlocks)
	for b := 0; b < a.nBlocks; b++ {
		base := b * blk
		var sum float64
		for i := 0; i < blk; i++ {
			sum += seg[base+i]
		}
		mean := sum / float64(blk)
		var acc float64
		for i := 0; i < blk; i++ {
			d := seg[base+i] - mean
			acc += d * d
		}
		variance := acc / float64(blk)
		lv[b] = 10.0*math.Log10(variance+1e-3) - vaDBOffset
	}
	thr := math.Max(a.floorDB+9.0, math.Max(a.peakDB-38.0, -66.0))
	g := make([]float64, a.nBlocks)
	for b := range g {
		g[b] = vaClamp01((lv[b] - thr) * 0.125)
	}
	var activity float64
	for i, idx := range a.gateIdx {
		activity += a.gateW[i] * g[idx]
	}
	silent := true
	for _, v := range lv {
		if v > thr {
			silent = false
			break
		}
	}
	b0 := (lo + blk - 1) / blk // ceil(lo / blk)
	b1 := hi / blk
	c := a.pastBlocks
	if b0 <= c && c < b1 {
		now := lv[c]
		if now < a.floorDB {
			a.floorDB = math.Max(-95.0, a.floorDB+0.5*(now-a.floorDB))
		} else {
			a.floorDB = math.Min(a.floorDB+0.004*math.Min(now-a.floorDB, 20.0), a.peakDB-35.0)
		}
	}
	realLo := max(c-1, b0)
	loudest := -120.0
	if realLo < b1 {
		loudest = lv[realLo]
		for b := realLo + 1; b < b1; b++ {
			if lv[b] > loudest {
				loudest = lv[b]
			}
		}
	}
	return activity, silent, loudest
}

func (a *VisemeAnalyzer) vaTrackPeak(loudest float64) {
	if loudest < vaMinSpeechDB {
		return
	}
	if loudest > a.peakDB {
		a.peakDB += 0.5 * (loudest - a.peakDB)
	}
	a.recentMax = math.Max(a.recentMax-0.4, loudest)
	a.peakN = math.Min(a.peakN+1.0, 50.0)
	a.peakDB += (a.recentMax - a.peakDB) / (a.peakN + 1.0)
}

// vaClosure returns 0..1 closure evidence.
func (a *VisemeAnalyzer) vaClosure(seg []float64, start int) float64 {
	n := a.clN
	band := make([][5]float64, n)
	db := make([][5]float64, n)
	pad := make([]float64, a.clNfft)
	for j := 0; j < n; j++ {
		off := a.clOff + j*a.blk
		var mean float64
		for i := 0; i < a.clWin; i++ {
			mean += seg[off+i]
		}
		mean /= float64(a.clWin)
		for i := 0; i < a.clWin; i++ {
			pad[i] = (seg[off+i] - mean) * a.clHann[i]
		}
		for i := a.clWin; i < a.clNfft; i++ {
			pad[i] = 0
		}
		spec := a.fftCl.Coefficients(nil, pad)
		pw := make([]float64, len(spec))
		for i, c := range spec {
			pw[i] = real(c)*real(c) + imag(c)*imag(c)
		}
		for b := 0; b < 5; b++ {
			var s float64
			for i := a.clEdges[b]; i < a.clEdges[b+1]; i++ {
				s += pw[i]
			}
			p := s * a.clNorm
			band[j][b] = p
			db[j][b] = 10.0*math.Log10(p+1e-3) - vaDBOffset
		}
	}

	low := func(j int) float64 { return db[j][0] }
	hiss := func(j int) float64 { return db[j][4] }
	oral := make([]float64, n)
	for j := 0; j < n; j++ {
		sum := band[j][1] + band[j][2] + band[j][3]
		oral[j] = 10.0*math.Log10(sum+1e-3) - vaDBOffset
	}
	front := func(j int) bool {
		return db[j][3]+a.clFrontNorm-db[j][2] > vaClosureFrontDB
	}

	nRef := a.clRefN
	for j := 0; j < nRef; j++ {
		centre := start + a.clOff + a.clWin/2 + a.blk*j
		sonorant := low(j) > oral[j]-15.0 && hiss(j) < oral[j]+3.0
		if int64(centre) > a.clLast {
			a.clLast = int64(centre)
			if sonorant {
				a.clHist = append(a.clHist, vaClosureWindow{centre, oral[j]})
			}
		}
	}
	horizon := start + a.clOff + a.clWin/2 + a.blk*(nRef-1) - a.clRefLen
	for len(a.clHist) > 0 && a.clHist[0].center < horizon {
		a.clHist = a.clHist[1:]
	}
	if len(a.clHist) == 0 {
		return 0.0
	}
	ref := a.clHist[0].oral
	for _, w := range a.clHist[1:] {
		if w.oral > ref {
			ref = w.oral
		}
	}

	// Frame span windows: indices nRef-1 .. n-1 (the last three).
	spanLo := nRef - 1
	drop := make([]float64, n-spanLo)
	for q, j := 0, spanLo; j < n; q, j = q+1, j+1 {
		if hiss(j) > ref-20.0 || front(j) {
			drop[q] = 0.0
		} else {
			drop[q] = ref - oral[j]
		}
	}
	var maxDrop float64
	for q := 0; q+1 < len(drop); q++ {
		m := math.Min(drop[q], drop[q+1])
		if m > maxDrop {
			maxDrop = m
		}
	}
	return vaClamp((maxDrop-vaClosureDropLo)/(vaClosureDropHi-vaClosureDropLo), 0, 1)
}

// vaIRFFT converts a power spectrum of nb bins (n12 = 2*(nb-1)) back to the
// autocorrelation at the LPC rate, applying numpy's 1/n normalization.
func (a *VisemeAnalyzer) vaIRFFT(pw []float64, n int) []float64 {
	coeff := make([]complex128, n/2+1)
	for i := range coeff {
		if i < len(pw) {
			coeff[i] = complex(pw[i], 0)
		}
	}
	out := a.fft12.Sequence(nil, coeff)
	inv := 1.0 / float64(n)
	for i := range out {
		out[i] *= inv
	}
	return out
}

func (a *VisemeAnalyzer) vaFormants(r12 []float64, f0 float64) (float64, float64) {
	p := vaOrder
	mu := vaPreemph
	r := r12[:p+2]
	rp := make([]float64, p+1)
	for k := 0; k <= p; k++ {
		var rm1 float64
		if k == 0 {
			rm1 = r[1]
		} else {
			rm1 = r[k-1]
		}
		rp[k] = (1.0+mu*mu)*r[k] - mu*(rm1+r[k+1])
		rp[k] *= a.lagWin[k]
	}
	tmat := mat.NewDense(p, p, nil)
	for i := 0; i < p; i++ {
		for j := 0; j < p; j++ {
			d := i - j
			if d < 0 {
				d = -d
			}
			tmat.Set(i, j, rp[d])
		}
	}
	rhs := mat.NewVecDense(p, make([]float64, p))
	for i := 0; i < p; i++ {
		rhs.SetVec(i, -rp[i+1])
	}
	var coef mat.VecDense
	if err := coef.SolveVec(tmat, rhs); err != nil {
		return 0, 0
	}

	comp := mat.NewDense(p, p, nil)
	for j := 0; j < p; j++ {
		comp.Set(0, j, -coef.AtVec(j))
	}
	for i := 1; i < p; i++ {
		comp.Set(i, i-1, 1.0)
	}
	var eig mat.Eigen
	if !eig.Factorize(comp, mat.EigenRight) {
		return 0, 0
	}
	vals := eig.Values(nil)
	type pole struct {
		f  float64
		bw float64
	}
	var poles []pole
	for _, z := range vals {
		re, im := real(z), imag(z)
		if im <= 0.0 || math.Hypot(re, im) <= 1e-6 {
			continue
		}
		f := math.Atan2(im, re) * (a.fsLpc / (2 * math.Pi))
		bw := -math.Log(math.Hypot(re, im)) * (a.fsLpc / math.Pi)
		bwLimit := 900.0
		if f >= 1500.0 {
			bwLimit = 600.0
		}
		if f > 150.0 && f < 5200.0 && bw < bwLimit {
			poles = append(poles, pole{f, bw})
		}
	}
	sort.Slice(poles, func(i, j int) bool { return poles[i].f < poles[j].f })
	freqs := make([]float64, len(poles))
	bws := make([]float64, len(poles))
	for i, pl := range poles {
		freqs[i] = pl.f
		bws[i] = pl.bw
	}
	f1, f2 := a.vaPick(freqs, bws, f0)
	if f2 == 0.0 {
		ac := make([]float64, p)
		for i := 0; i < p; i++ {
			ac[i] = coef.AtVec(i)
		}
		f1, f2 = a.vaEnvelopePeaks(ac)
	}
	return f1, f2
}

func (a *VisemeAnalyzer) vaPick(freqs, bws []float64, f0 float64) (float64, float64) {
	src := math.Max(250.0, vaSourcePoleF0*f0)
	f1 := 0.0
	i := 0
	for i < len(freqs) {
		fr := freqs[i]
		if fr > vaF1Max {
			return 0, 0
		}
		if fr >= 200.0 {
			if fr < src && bws[i] > 250.0 && i+1 < len(freqs) && freqs[i+1] <= vaF1Max &&
				bws[i+1] < bws[i] {
				i++
				continue
			}
			f1 = fr
			break
		}
		i++
	}
	if f1 == 0.0 {
		return 0, 0
	}
	for j := i + 1; j < len(freqs); j++ {
		fr := freqs[j]
		if fr >= f1+150.0 {
			if fr <= 3400.0 {
				return f1, fr
			}
			return f1, 0.0
		}
	}
	return f1, 0.0
}

func (a *VisemeAnalyzer) vaEnvelopePeaks(coef []float64) (float64, float64) {
	in := make([]float64, 512)
	in[0] = 1.0
	copy(in[1:], coef)
	spec := a.fftEnv.Coefficients(nil, in)
	mag := make([]float64, len(spec))
	for i, c := range spec {
		mag[i] = real(c)*real(c) + imag(c)*imag(c)
	}
	var peaks []float64
	for j := 1; j <= 255; j++ {
		if mag[j] < mag[j-1] && mag[j] <= mag[j+1] {
			peaks = append(peaks, a.envFreqs[j])
		}
	}
	f1 := 0.0
	for _, fr := range peaks {
		if fr >= 200.0 && fr <= vaF1Max {
			f1 = fr
			break
		}
	}
	if f1 == 0.0 {
		return 0, 0
	}
	f2 := 0.0
	for _, fr := range peaks {
		if fr >= f1+150.0 && fr <= 3400.0 {
			f2 = fr
			break
		}
	}
	return f1, f2
}

func (a *VisemeAnalyzer) vaStep(seg []float64, start, lo, hi int) VisemeFrame {
	activity, silent, loudest := a.vaGate(seg, lo, hi)
	closure := a.vaClosure(seg, start)

	w := seg[len(seg)-a.win:]
	var mean float64
	for _, v := range w {
		mean += v
	}
	mean /= float64(a.win)
	ww := make([]float64, a.win)
	var energy float64
	for i := 0; i < a.win; i++ {
		ww[i] = (w[i] - mean) * a.hann[i]
		energy += ww[i] * ww[i]
	}
	winDB := 10.0*math.Log10(energy/a.hannPow+1e-3) - vaDBOffset
	loud := vaClamp01((winDB - a.peakDB + 30.0) / 24.0)

	voiced := false
	f1, f2 := 0.0, 0.0
	var raw [6]float64
	jaw := 0.0

	if silent || activity <= 0.0 || energy <= 0.0 {
		raw[0] = 1.0
		a.prevLag = 0
	} else {
		pad := make([]float64, a.nfft)
		copy(pad, ww)
		spec := a.fftBig.Coefficients(nil, pad)
		pw := make([]float64, len(spec))
		var total float64 = 1e-12
		for i, c := range spec {
			pw[i] = real(c)*real(c) + imag(c)*imag(c)
			if i >= 1 {
				total += pw[i]
			}
		}
		var hfSum float64
		for i := a.hiBin; i < len(pw); i++ {
			hfSum += pw[i]
		}
		hf := hfSum / total

		r12 := a.vaIRFFT(pw[:a.nb], a.n12)
		rnLen := a.lagHi - a.lagLo + 1
		rn := make([]float64, rnLen)
		for i := 0; i < rnLen; i++ {
			rn[i] = r12[a.lagLo+i] / (r12[0]*a.winAC[i] + 1e-12)
		}
		li := 0
		for i := 1; i < rnLen; i++ {
			if rn[i] > rn[li] {
				li = i
			}
		}
		vpk := 0.0
		if li > 0 && hf < 0.35 {
			vpk = rn[li]
		}
		lag := li + a.lagLo
		prev := a.prevLag
		if vpk > 0.45 {
			a.prevLag = lag
		} else {
			a.prevLag = 0
		}
		clear := vpk > 0.6 && prev > 0 && math.Abs(float64(lag-prev)) <= 0.12*float64(lag)
		if clear {
			a.vaTrackPeak(loudest)
		}
		voiced = vpk > 0.45 && loud > 0.15
		f0 := math.Exp(a.logF0)
		if voiced {
			half := lag/2 - a.lagLo
			if half >= 0 && rn[half] > 0.85*vpk {
				li = half
			}
			f0 = a.fsLpc / float64(li+a.lagLo)
			a.vaUpdateF0(f0, vpk, loud)
		}
		sonorant := voiced || (hf < 0.2 && loud > 0.3)
		if sonorant {
			f1, f2 = a.vaFormants(r12, f0)
		}
		nasal := 0.0
		if voiced {
			nasal = a.vaNasality(pw)
		}
		presence := activity * math.Min(1.0, loud*1.6)
		if sonorant && f1 != 0.0 && f2 != 0.0 {
			post, j := a.vaVowelScores(f1, f2, vpk, loud, math.Max(closure, nasal) < 0.3)
			weight := presence
			if !voiced {
				weight = 0.7 * presence
			}
			for i := 0; i < 5; i++ {
				raw[1+i] = weight * post[i]
			}
			raw[0] = 1.0 - weight
			jaw = j
		} else if hf > 0.3 && !voiced {
			hiss := presence * 0.55
			if a.shape != "X" {
				hiss = presence * 0.85
			}
			raw[2] = 0.7 * hiss
			raw[4] = 0.3 * hiss
			raw[0] = 1.0 - hiss
			jaw = 0.15
		} else {
			raw[0] = 1.0 - 0.6*presence
			cur := vaShapeIndex(a.shape)
			idx := cur
			if idx == 0 {
				idx = 4
			}
			raw[idx] += 0.6 * presence
			jaw = 0.3
		}
		shut := math.Max(closure, nasal)
		if shut > 0.0 {
			for i := 1; i < 6; i++ {
				raw[i] *= 1.0 - shut
			}
			var rest float64
			for i := 1; i < 6; i++ {
				rest += raw[i]
			}
			raw[0] = 1.0 - rest
			jaw *= 1.0 - shut
		}
	}

	openTarget := jaw * (0.35 + 0.65*loud)
	return a.vaDecide(raw, silent, closure, openTarget, loud, voiced, f1, f2)
}

func (a *VisemeAnalyzer) vaNasality(pw []float64) float64 {
	b := a.nasalBins
	low := vaSum(pw[b[0]:b[1]]) + 1e-9
	mid := vaSum(pw[b[2]:b[3]]) + 1e-9
	f2r := vaSum(pw[b[3]:b[4]]) + 1e-9
	f3r := vaSum(pw[b[4]:b[5]]) + 1e-9
	s1 := (10.0*math.Log10(low/mid) - 24.0) / 6.0
	s2 := (10.0*math.Log10(low/f2r) - 28.0) / 6.0
	s3 := (10.0*math.Log10(low/f3r) - 33.0) / 6.0
	return vaClamp01(s1) * vaClamp01(s2) * vaClamp01(s3)
}

func (a *VisemeAnalyzer) vaUpdateF0(f0, vpk, loud float64) {
	if vpk < 0.6 || loud < 0.5 {
		return
	}
	lf := math.Log(f0)
	if a.f0N > 20 && math.Abs(lf-a.logF0) > 0.7 {
		return
	}
	a.f0N = math.Min(a.f0N+1.0, 200.0)
	a.logF0 += (lf - a.logF0) / math.Max(a.f0N, 10.0)
}

func (a *VisemeAnalyzer) vaVowelScores(f1, f2, vpk, loud float64, learn bool) ([5]float64, float64) {
	c1, c2 := a.vaCentre()
	n := [2]float64{math.Log(f1) - c1, math.Log(f2) - c2}
	var maha [5]float64
	var d2 [5]float64
	minD2 := math.Inf(1)
	for i := 0; i < 5; i++ {
		dx := (n[0] - vaMean[i][0]) / vaSD[i][0]
		dy := (n[1] - vaMean[i][1]) / vaSD[i][1]
		maha[i] = dx*dx + dy*dy
		d2[i] = maha[i] + vaLogDet[i]
		if d2[i] < minD2 {
			minD2 = d2[i]
		}
	}
	var post [5]float64
	var sum float64
	for i := 0; i < 5; i++ {
		post[i] = math.Exp(-0.5 * (d2[i] - minD2))
		sum += post[i]
	}
	for i := range post {
		post[i] /= sum
	}
	nearest := math.Inf(1)
	for _, m := range maha {
		if m < nearest {
			nearest = m
		}
	}
	if nearest > 6.0 {
		conf := math.Exp(-(nearest - 6.0) / 4.0)
		ps := a.scores[1] + a.scores[2] + a.scores[3] + a.scores[4] + a.scores[5]
		var prev [5]float64
		if ps > 0.05 {
			for i := 0; i < 5; i++ {
				prev[i] = a.scores[1+i] / ps
			}
		} else {
			prev = [5]float64{0.2, 0.2, 0.2, 0.2, 0.2}
		}
		for i := 0; i < 5; i++ {
			post[i] = conf*post[i] + (1.0-conf)*prev[i]
		}
	}
	if learn && vpk > 0.6 && loud > 0.4 && nearest < 9.0 {
		for k := 0; k < 2; k++ {
			clipped := vaClamp(n[k], -0.6, 0.6)
			a.cenSum[k] += clipped + [2]float64{c1, c2}[k]
		}
		a.cenN += 1.0
		if a.cenN > 1500.0 {
			scale := 1500.0 / a.cenN
			a.cenSum[0] *= scale
			a.cenSum[1] *= scale
			a.cenN = 1500.0
		}
	}
	jaw := vaClamp(0.45+0.8*n[0], 0.12, 1.0)
	t := vaClamp01((0.42 - jaw*(0.35+0.65*loud)) / 0.2)
	if t > 0.0 {
		post[3] += t * post[0]
		post[0] *= 1.0 - t
		post[2] += t * post[4]
		post[4] *= 1.0 - t
	}
	return post, jaw
}

func (a *VisemeAnalyzer) vaDecide(raw [6]float64, silent bool, closure, openTarget, loud float64,
	voiced bool, f1, f2 float64) VisemeFrame {
	if silent {
		a.scores = raw
	} else {
		onset := a.shape == "X" && raw[0] < 0.5
		keep := vaScoreKeep
		if onset || closure >= 0.5 {
			keep = 0.1
		}
		for i := 0; i < 6; i++ {
			a.scores[i] = keep*a.scores[i] + (1.0-keep)*raw[i]
		}
	}
	sc := a.scores
	cand := 0
	for i := 1; i < 6; i++ {
		if sc[i] > sc[cand] {
			cand = i
		}
	}
	cur := vaShapeIndex(a.shape)
	closing := closure >= vaCloseNow && cand == 0 && a.openRun >= vaMinHold
	if silent || closing {
		if a.shape != "X" {
			a.shape = "X"
			a.held = 1
		} else {
			a.held++
		}
	} else if cand != cur && a.held >= vaMinHold && sc[cand] > sc[cur]+vaMargin {
		a.shape = vaShapes[cand]
		a.held = 1
	} else {
		a.held++
	}
	if a.shape == "X" {
		a.openRun = 0
	} else {
		a.openRun++
	}
	if a.shape == "X" {
		a.open = 0.0
	} else {
		target := math.Max(0.1, openTarget)
		alpha := 0.45
		if target > a.open {
			alpha = 0.7
		}
		a.open += alpha * (target - a.open)
	}
	level := loud
	if silent || (a.shape == "X" && !voiced) {
		level = 0.0
	}
	levelAlpha := 0.2
	if level > a.level {
		levelAlpha = 0.6
	}
	a.level += levelAlpha * (level - a.level)

	scores := make(map[string]float64, 6)
	for i, s := range vaShapes {
		scores[s] = sc[i]
	}
	out := VisemeFrame{
		Shape:    a.shape,
		Openness: vaRound4(a.open),
		Level:    vaRound4(a.level),
		Voiced:   voiced,
		Scores:   scores,
	}
	if voiced {
		out.F1 = vaRound1(f1)
		out.F2 = vaRound1(f2)
	}
	return out
}

// -- small math helpers -------------------------------------------------------

func vaShapeIndex(s string) int {
	for i, x := range vaShapes {
		if x == s {
			return i
		}
	}
	return 0
}

func vaHann(n int) []float64 {
	h := make([]float64, n)
	den := float64(n + 1)
	for j := 0; j < n; j++ {
		h[j] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(j+1)/den)
	}
	return h
}

func vaDot(a, b []float64) float64 {
	var s float64
	for i := range a {
		s += a[i] * b[i]
	}
	return s
}

func vaSum(a []float64) float64 {
	var s float64
	for _, v := range a {
		s += v
	}
	return s
}

func vaClamp(x, lo, hi float64) float64 {
	if x < lo {
		return lo
	}
	if x > hi {
		return hi
	}
	return x
}

func vaClamp01(x float64) float64 { return vaClamp(x, 0, 1) }

func vaRoundInt(x float64) int { return int(math.RoundToEven(x)) }

func vaRound4(x float64) float64 { return math.RoundToEven(x*1e4) / 1e4 }

func vaRound1(x float64) float64 { return math.RoundToEven(x*10) / 10 }

func vaCeilLog2(x float64) int {
	if x <= 1 {
		return 0
	}
	return int(math.Ceil(math.Log2(x)))
}
