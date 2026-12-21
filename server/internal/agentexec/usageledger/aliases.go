package usageledger

// Exported aliases to unexported concrete records keep the application
// record ratchet at zero while exposing the white-box engine API.

type Path = path
type Key = key
type File = fileState
type Meter = meter
type Report = report
type DirBook = dirBook
type Range = rangeType
type Status = statusType
type Request = requestType
type BackfillFile = backfillFile
type Limiter = limiter
type LimitedReader = limitedReader
type OpencodeQuery = opencodeQuery
type ResplitStatus = resplitStatus
type GitPlace = gitPlace
type HostPorts = hostPorts
