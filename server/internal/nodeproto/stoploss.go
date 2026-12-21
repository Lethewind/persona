package nodeproto

// StopLossSync is the optional bidirectional stop-loss synchronization capability.
// Nodes announce it in Announced (never Required) and Managers advertise it in NodeInfoQuery.ManagerFeatures
// so N/N-1 peers interoperate without deadlocking reconnect sync barriers.
const StopLossSync = "stoploss_sync_v1"

// MethodStopLossSync pushes an authoritative monotonic stop-loss snapshot to a node over ControlLane.
const MethodStopLossSync = "control.stoploss.sync"

// EventStopLossSync delivers asynchronous stop-loss snapshot updates to a node over ControlLane.
const EventStopLossSync = "control.stoploss.event"
