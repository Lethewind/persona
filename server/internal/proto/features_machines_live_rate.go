package proto

// FeatureMachinesLiveRate announces GET /api/v1/machines/live-rate: the fleet's
// five-second sliding-window output TPS, approximate RPM and active sessions,
// aggregated in memory by the manager (#36157).
const FeatureMachinesLiveRate = "machines_live_rate"

func init() { Features = append(Features, FeatureMachinesLiveRate) }
