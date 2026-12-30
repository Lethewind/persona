package termhost

// ControlRequest is the phone's desired terminal grid and takeover/fit flags. It carries no exported fields so the
// package adds no exported-record shape; the node maps its wire DTO into it.
type ControlRequest struct {
	cols     int
	rows     int
	takeover bool
	fit      bool
}

// NewControlRequest builds a control request.
func NewControlRequest(cols, rows int, takeover, fit bool) ControlRequest {
	return ControlRequest{cols: cols, rows: rows, takeover: takeover, fit: fit}
}

// Cols is the requested columns.
func (c ControlRequest) Cols() int { return c.cols }

// Rows is the requested rows.
func (c ControlRequest) Rows() int { return c.rows }

// Takeover reports whether an attached slot may be taken.
func (c ControlRequest) Takeover() bool { return c.takeover }

// Fit reports whether the terminal may be driven by fitting its screen.
func (c ControlRequest) Fit() bool { return c.fit }

// WatchOutcome is the result of starting a watch/control/fit. Its fields are unexported.
type WatchOutcome struct {
	cols        int
	rows        int
	control     bool
	fitted      bool
	localOutput bool
}

// Cols is the streamed grid width.
func (o WatchOutcome) Cols() int { return o.cols }

// Rows is the streamed grid height.
func (o WatchOutcome) Rows() int { return o.rows }

// Control reports whether the phone drives the terminal.
func (o WatchOutcome) Control() bool { return o.control }

// Fitted reports whether the drive is a screen-fit rather than a frame stream.
func (o WatchOutcome) Fitted() bool { return o.fitted }

// LocalOutput reports whether a local output watch is attached.
func (o WatchOutcome) LocalOutput() bool { return o.localOutput }
