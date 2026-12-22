package node

import larkgate "github.com/nwverse/persona/server/internal/node/larkgate"

// Thin delegation shims: the Lark gate engine lives in internal/node/larkgate (#33387 Wave 4-Lark).

type larkCall = larkgate.LarkCall
type larkVerdict = larkgate.LarkVerdict
type larkExtraPATH = larkgate.LarkExtraPATH
type larkCardContext = larkgate.LarkCardContext
type larkRisk = larkgate.LarkRisk
type larkDownloadOpts = larkgate.LarkDownloadOpts

const larkInvalidClientIDMsg = larkgate.LarkInvalidClientIDMsg
const larkCardContextAgent = larkgate.LarkCardContextAgent
const larkCLIMissing = larkgate.LarkCLIMissing
const larkProfileEnvName = larkgate.LarkProfileEnvName
const larkLoginPATHRetry = larkgate.LarkLoginPATHRetry
const larkLoginPATHMark = larkgate.LarkLoginPATHMark

var timeoutArg = larkgate.TimeoutArg
var commandWrappers = larkgate.CommandWrappers
var commandShells = larkgate.CommandShells
var larkCardContextTimeout = larkgate.LarkCardContextTimeout
var larkCLIRe = larkgate.LarkCLIRe
var classifyLark = larkgate.ClassifyLark
var classifyLarkRelaxedWithPolicy = larkgate.ClassifyLarkRelaxedWithPolicy
var larkReadFormattingPipeline = larkgate.LarkReadFormattingPipeline
var isAssignment = larkgate.IsAssignment
var safeRedirect = larkgate.SafeRedirect
var gateOf = larkgate.GateOf
var larkShellManaged = larkgate.LarkShellManaged
var parseGateCall = larkgate.ParseGateCall
var inspectSortArgs = larkgate.InspectSortArgs
var readBodyFileMeta = larkgate.ReadBodyFileMeta
var textMentionsGateOrCLI = larkgate.TextMentionsGateOrCLI
var trustedPATH = larkgate.TrustedPATH
var sshRemoteCommand = larkgate.SshRemoteCommand
var larkGateRules = larkgate.LarkGateRules
var larkDecision = larkgate.LarkDecision
var larkGateRead = larkgate.LarkGateRead
var larkCallRead = larkgate.LarkCallRead
var firstLarkForGate = larkgate.FirstLarkForGate
var firstLark = larkgate.FirstLark
var bodyMatches = larkgate.BodyMatches
var larkPattern = larkgate.LarkPattern
var gateRawRouteSuspectsOutbound = larkgate.GateRawRouteSuspectsOutbound
var larkSummary = larkgate.LarkSummary
var larkSummaryWithContext = larkgate.LarkSummaryWithContext
var prettyBody = larkgate.PrettyBody
var larkBypassSafe = larkgate.LarkBypassSafe
var larkCallCanBypass = larkgate.LarkCallCanBypass
var larkCallOutwardWrite = larkgate.LarkCallOutwardWrite
var isCommandLookupFlag = larkgate.IsCommandLookupFlag
var unwrapCommand = larkgate.UnwrapCommand
var shellScriptIndex = larkgate.ShellScriptIndex
var executionWord = larkgate.ExecutionWord
var dynamicCommandName = larkgate.DynamicCommandName
var summarizeGatedCommand = larkgate.SummarizeGatedCommand
var describeLarkDownloadApproval = larkgate.DescribeLarkDownloadApproval
var proveGateReadOnlyArgs = larkgate.ProveGateReadOnlyArgs
var proveLarkCLIReadOnlyArgs = larkgate.ProveLarkCLIReadOnlyArgs
var larkInvalidClientIDReason = larkgate.LarkInvalidClientIDReason
var parseLarkCLIArgs = larkgate.ParseLarkCLIArgs
var parseLarkCLIWithOpts = larkgate.ParseLarkCLIWithOpts
var parseLarkCLIArgsWithOpts = larkgate.ParseLarkCLIArgsWithOpts
var flagValue = larkgate.FlagValue
var parseLoginPATH = larkgate.ParseLoginPATH
var larkCLIProfile = larkgate.LarkCLIProfile
var larkCallOutboundMessage = larkgate.LarkCallOutboundMessage
var larkCallBotExempt = larkgate.LarkCallBotExempt
var larkCallFamilyKey = larkgate.LarkCallFamilyKey
var larkCallUserMessageSend = larkgate.LarkCallUserMessageSend
var larkCallsHaveUserMessageSend = larkgate.LarkCallsHaveUserMessageSend
var larkFamilyKeys = larkgate.LarkFamilyKeys
var larkKnownWrite = larkgate.LarkKnownWrite
var gateWrite = larkgate.GateWrite
var callTitle = larkgate.CallTitle
