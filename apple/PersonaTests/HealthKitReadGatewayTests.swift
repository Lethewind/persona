#if os(iOS)
import Foundation
import HealthKit
import Testing
@testable import Persona

struct HealthKitReadGatewayTests {
    @Test func invalidRecordAnchorIsCursorExpiredInsteadOfRestartingFromNil() async throws {
        let gateway = HealthKitReadGateway()
        do {
            _ = try await gateway.records(.steps, start: relayTestNow.addingTimeInterval(-3600),
                                          end: relayTestNow, limit: 20, token: "not-an-anchor")
            Issue.record("Invalid anchor was accepted")
        } catch let failure as HealthReadFailure {
            #expect(failure.code == .cursorExpired)
        }
    }

    @Test func invalidChangeAnchorIsCursorExpired() async throws {
        let gateway = HealthKitReadGateway()
        do {
            _ = try await gateway.changes(.steps, token: "hkc1.bad", limit: 20)
            Issue.record("Invalid change anchor was accepted")
        } catch let failure as HealthReadFailure {
            #expect(failure.code == .cursorExpired)
        }
    }

    @Test func changeAnchorDropsTheOriginalEndOnlyAfterBaseline() {
        let end = relayTestNow
        #expect(HealthKitReadGateway.changeQueryEnd(originalEnd: end, anchor: nil) == end)
        #expect(HealthKitReadGateway.changeQueryEnd(originalEnd: end, anchor: Data()) == nil)
        #expect(HealthKitReadGateway.changeQueryEnd(originalEnd: end, anchor: Data("anchor".utf8)) == nil)
    }

    @Test func aWindowWithoutSamplesIsNotAFailedRead() {
        #expect(HealthKitReadGateway.isNoData(HKError(.errorNoData)))
        #expect(!HealthKitReadGateway.isNoData(HKError(.errorDatabaseInaccessible)))
        #expect(!HealthKitReadGateway.isNoData(HKError(.errorAuthorizationDenied)))
    }

    @Test func sleepSummaryClipsToWindowMergesOverlapsAndCountsMinutesOnce() {
        let start = relayTestNow.addingTimeInterval(-3600)
        let end = relayTestNow
        let intervals = [
            HealthKitReadGateway.SleepInterval(start: start.addingTimeInterval(-600), end: start.addingTimeInterval(600)),
            HealthKitReadGateway.SleepInterval(start: start.addingTimeInterval(300), end: start.addingTimeInterval(900)),
            HealthKitReadGateway.SleepInterval(start: start.addingTimeInterval(1200), end: start.addingTimeInterval(1800)),
        ]
        let minutes = HealthKitReadGateway.mergedSleepMinutes(intervals, start: start, end: end)
        // [start, start+900] after clipping plus [start+1200, start+1800] = 25 minutes.
        #expect(minutes == 25)
    }
}
#endif
