package apilogger

// StatusCat is the outcome of a step of a task or request. Write it with the
// Status field: apilogger.Status(apilogger.StatusCatPassed).
type StatusCat struct {
	Type string
}

var (
	StatusCatPassed  = StatusCat{Type: "Passed"}
	StatusCatPending = StatusCat{Type: "Pending"}
	StatusCatFailed  = StatusCat{Type: "Failed"}
	StatusCatSkipped = StatusCat{Type: "Skipped"}
	StatusCatDebug   = StatusCat{Type: "Debug"}
)
