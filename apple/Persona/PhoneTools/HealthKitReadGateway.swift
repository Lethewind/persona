#if os(iOS)
import Foundation
import HealthKit

/// The relay's only HealthKit entry point. Every operation is a one-shot foreground read. In particular this type has
/// no write, observer, background-delivery, snapshot-store, workout-queue or intake-sync API.
nonisolated final class HealthKitReadGateway: HealthReadGateway {
    private let store = HKHealthStore()

    func permission() async -> HealthBridgePermission {
        HealthAccess.relayPermission()
    }

    func summary(_ type: HealthReadType, start: Date, end: Date) async throws -> Double? {
        try Task.checkCancellation()
        switch type {
        case .sleep:
            let intervals = try await sleepIntervals(start: start, end: end)
            return Self.mergedSleepMinutes(intervals, start: start, end: end)
        case .workout:
            return try await workoutMinutes(start: start, end: end)
        case .steps, .heartRate, .activeEnergy, .distance:
            guard let quantityType = Self.sampleType(type) as? HKQuantityType else {
                throw HealthReadFailure(.unsupported, "This Health data type is unavailable")
            }
            let unit = Self.unit(for: type)
            let options: HKStatisticsOptions = type == .heartRate ? .discreteAverage : .cumulativeSum
            let value: Double? = try await query { gate in
                HKStatisticsQuery(quantityType: quantityType,
                                  quantitySamplePredicate: HKQuery.predicateForSamples(withStart: start, end: end, options: []),
                                  options: options) { _, statistics, error in
                    if let error, !Self.isNoData(error) {
                        gate.fail(error)
                    } else if let statistics {
                        let quantity = type == .heartRate ? statistics.averageQuantity() : statistics.sumQuantity()
                        gate.succeed(quantity?.doubleValue(for: unit))
                    } else {
                        gate.succeed(nil)
                    }
                }
            }
            return value
        }
    }

    /// HealthKit answers a statistics query with this when the window has no samples: no value, not a failed read.
    static func isNoData(_ error: any Error) -> Bool {
        (error as? HKError)?.code == .errorNoData
    }

    func records(_ type: HealthReadType, start: Date, end: Date, limit: Int, token: String?) async throws -> HealthRecordPage {
        guard let sampleType = Self.sampleType(type) else {
            throw HealthReadFailure(.unsupported, "This Health data type is unavailable")
        }
        let anchor = try Self.decodeRecordAnchor(token)
        let observedAt = Date()
        let batch = try await anchored(type, sampleType: sampleType, start: start, end: end, limit: limit,
                                       anchor: anchor, observedAt: observedAt) { sample in
            Self.record(sample, type: type, observedAt: observedAt)
        }
        let next = batch.count >= limit ? Self.encodeRecordAnchor(batch.next) : nil
        return HealthRecordPage(items: batch.items, nextToken: next)
    }

    func changesBaseline(_ type: HealthReadType, start: Date, end: Date, limit: Int) async throws -> HealthChangePage {
        try await changes(type, start: start, end: end, limit: limit, anchor: nil)
    }

    func changes(_ type: HealthReadType, token: String, limit: Int) async throws -> HealthChangePage {
        guard let decoded = Self.decodeChangeToken(token) else {
            throw HealthReadFailure(.cursorExpired, "The HealthKit change anchor is invalid or belongs to another query")
        }
        return try await changes(type, start: decoded.start, end: decoded.end, limit: limit, anchor: decoded.anchor)
    }

    func workouts(start: Date, end: Date, limit: Int, token: String?) async throws -> HealthWorkoutPage {
        let anchor = try Self.decodeRecordAnchor(token, prefix: "hkw1.")
        let batch: AnchorBatch<HealthReadWorkout> = try await anchored(.workout, sampleType: HKObjectType.workoutType(), start: start, end: end,
                                       limit: limit, anchor: anchor, observedAt: Date()) { sample -> HealthReadWorkout? in
            guard let workout = sample as? HKWorkout else { return nil }
            return Self.workout(workout)
        }
        let next = batch.count >= limit ? Self.encodeRecordAnchor(batch.next, prefix: "hkw1.") : nil
        return HealthWorkoutPage(items: batch.items, nextToken: next)
    }

    // MARK: Anchored queries

    private struct AnchorBatch<Item: Sendable>: Sendable {
        let items: [Item]
        let deleted: [String]
        let next: Data?
        let count: Int
    }

    private func anchored<Item: Sendable>(_ type: HealthReadType, sampleType: HKSampleType,
                                          start: Date, end: Date?, limit: Int, anchor: Data?, observedAt: Date,
                                          map: @escaping @Sendable (HKSample) -> Item?) async throws -> AnchorBatch<Item> {
        let previous = try Self.unarchiveAnchor(anchor)
        let result: AnchorBatch<Item> = try await query { gate in
            let predicate = HKQuery.predicateForSamples(withStart: start, end: end, options: [])
            return HKAnchoredObjectQuery(type: sampleType, predicate: predicate, anchor: previous, limit: limit) { _, added, deleted, next, error in
                if let error {
                    gate.fail(error)
                    return
                }
                let items = (added ?? []).compactMap(map)
                let deletedIDs = (deleted ?? []).map { $0.uuid.uuidString.lowercased() }
                let archived = next.flatMap { try? NSKeyedArchiver.archivedData(withRootObject: $0, requiringSecureCoding: true) }
                gate.succeed(AnchorBatch(items: items, deleted: deletedIDs, next: archived,
                                         count: (added?.count ?? 0) + deletedIDs.count))
            }
        }
        try Task.checkCancellation()
        _ = type
        _ = observedAt
        return result
    }

    /// The baseline history query keeps the original fixed `end`. Once an anchor exists, the change stream owns its
    /// start and an end predicate would permanently skip samples added after that original end.
    static func changeQueryEnd(originalEnd: Date, anchor: Data?) -> Date? {
        anchor == nil ? originalEnd : nil
    }

    private func changes(_ type: HealthReadType, start: Date, end: Date, limit: Int, anchor: Data?) async throws -> HealthChangePage {
        guard let sampleType = Self.sampleType(type) else {
            throw HealthReadFailure(.unsupported, "This Health data type is unavailable")
        }
        let observedAt = Date()
        let batch: AnchorBatch<HealthReadChange> = try await anchored(type, sampleType: sampleType, start: start,
                                       end: Self.changeQueryEnd(originalEnd: end, anchor: anchor),
                                       limit: limit, anchor: anchor, observedAt: observedAt) { sample -> HealthReadChange? in
            guard let record = Self.record(sample, type: type, observedAt: observedAt) else { return nil }
            return HealthReadChange(type: type, op: "upsert", record: record, deletedID: nil, changedAt: observedAt)
        }
        let deletions = batch.deleted.map {
            HealthReadChange(type: type, op: "delete", record: nil, deletedID: $0, changedAt: nil)
        }
        let next = Self.encodeChangeAnchor(batch.next, start: start, end: end)
        return HealthChangePage(items: batch.items + deletions, nextToken: next, hasMore: batch.count >= limit)
    }

    private func query<Value: Sendable>(_ make: @escaping @Sendable (SingleResume<Value>) -> HKQuery) async throws -> Value {
        do {
            return try await HealthQueryExecution<Value>(store: store).result(makeQuery: make)
        } catch is CancellationError {
            throw CancellationError()
        } catch let error as HealthReadFailure {
            throw error
        } catch {
            if let code = (error as? HKError)?.code {
                switch code {
                case .errorDatabaseInaccessible:
                    throw HealthReadFailure(.unavailable, "iPhone is locked or Apple Health is unavailable; unlock it and try again")
                case .errorAuthorizationNotDetermined:
                    throw HealthReadFailure(.permissionRequired, "Allow Persona to read Apple Health in Settings first")
                case .errorAuthorizationDenied:
                    throw HealthReadFailure(.permissionDenied, "Apple Health read access was denied")
                default:
                    break
                }
            }
            throw HealthReadFailure(.unavailable, "Apple Health could not complete the read")
        }
    }

    // MARK: Sleep and workout summaries

    nonisolated struct SleepInterval: Sendable {
        let start: Date
        let end: Date
    }

    private func sleepIntervals(start: Date, end: Date) async throws -> [SleepInterval] {
        guard let type = HKObjectType.categoryType(forIdentifier: .sleepAnalysis) else { return [] }
        let asleep = Set(HKCategoryValueSleepAnalysis.allAsleepValues.map(\.rawValue))
        return try await query { gate in
            HKSampleQuery(sampleType: type,
                          predicate: HKQuery.predicateForSamples(withStart: start, end: end, options: []),
                          limit: HKObjectQueryNoLimit, sortDescriptors: nil) { _, samples, error in
                if let error {
                    gate.fail(error)
                    return
                }
                let intervals = (samples ?? []).compactMap { sample -> SleepInterval? in
                    guard let sample = sample as? HKCategorySample, asleep.contains(sample.value) else { return nil }
                    return SleepInterval(start: sample.startDate, end: sample.endDate)
                }
                gate.succeed(intervals)
            }
        }
    }

    static func mergedSleepMinutes(_ intervals: [SleepInterval], start: Date, end: Date) -> Double {
        let clipped = intervals.map {
            SleepInterval(start: max(start, $0.start), end: min(end, $0.end))
        }.filter { $0.end > $0.start }.sorted { $0.start < $1.start }
        var merged: [SleepInterval] = []
        for interval in clipped {
            if let last = merged.last, interval.start <= last.end {
                merged[merged.count - 1] = SleepInterval(start: last.start, end: max(last.end, interval.end))
            } else {
                merged.append(interval)
            }
        }
        return merged.reduce(0) { $0 + $1.end.timeIntervalSince($1.start) } / 60
    }

    private func workoutMinutes(start: Date, end: Date) async throws -> Double? {
        let total: Double = try await query { gate in
            HKSampleQuery(sampleType: HKObjectType.workoutType(),
                          predicate: HKQuery.predicateForSamples(withStart: start, end: end, options: []),
                          limit: HKObjectQueryNoLimit, sortDescriptors: nil) { _, samples, error in
                if let error {
                    gate.fail(error)
                } else {
                    let duration = (samples ?? []).compactMap { $0 as? HKWorkout }.reduce(0.0) { $0 + $1.duration }
                    gate.succeed(duration / 60)
                }
            }
        }
        return total > 0 ? total : nil
    }

    // MARK: Mapping

    private static func sampleType(_ type: HealthReadType) -> HKSampleType? {
        switch type {
        case .steps: HKObjectType.quantityType(forIdentifier: .stepCount)
        case .heartRate: HKObjectType.quantityType(forIdentifier: .heartRate)
        case .activeEnergy: HKObjectType.quantityType(forIdentifier: .activeEnergyBurned)
        case .distance: HKObjectType.quantityType(forIdentifier: .distanceWalkingRunning)
        case .sleep: HKObjectType.categoryType(forIdentifier: .sleepAnalysis)
        case .workout: HKObjectType.workoutType()
        }
    }

    private static func unit(for type: HealthReadType) -> HKUnit {
        switch type {
        case .steps: .count()
        case .heartRate: .count().unitDivided(by: .minute())
        case .activeEnergy: .kilocalorie()
        case .distance: .meter()
        case .sleep: .minute()
        case .workout: .minute()
        }
    }

    private static func record(_ sample: HKSample, type: HealthReadType, observedAt: Date) -> HealthReadRecord? {
        let id = sample.uuid.uuidString.lowercased()
        switch type {
        case .steps, .heartRate, .activeEnergy, .distance:
            guard let quantity = sample as? HKQuantitySample else { return nil }
            return HealthReadRecord(id: id, type: type, start: sample.startDate, end: sample.endDate,
                                    value: quantity.quantity.doubleValue(for: unit(for: type)), label: nil)
        case .sleep:
            guard let category = sample as? HKCategorySample,
                  HKCategoryValueSleepAnalysis.allAsleepValues.map(\.rawValue).contains(category.value) else { return nil }
            return HealthReadRecord(id: id, type: type, start: sample.startDate, end: sample.endDate,
                                    value: sample.endDate.timeIntervalSince(sample.startDate) / 60,
                                    label: HealthCatalog.categoryLabel(HealthCatalog.entry(named: "sleep_analysis")!,
                                                                       value: category.value))
        case .workout:
            guard let workout = sample as? HKWorkout else { return nil }
            return HealthReadRecord(id: id, type: type, start: sample.startDate, end: sample.endDate,
                                    value: workout.duration / 60, label: activityName(workout.workoutActivityType))
        }
        _ = observedAt
    }

    private static func workout(_ workout: HKWorkout) -> HealthReadWorkout {
        let heartRate = workout.statistics(for: HKQuantityType(.heartRate))
        let average = heartRate?.averageQuantity()?.doubleValue(for: unit(for: .heartRate))
        let maximum = heartRate?.maximumQuantity()?.doubleValue(for: unit(for: .heartRate))
        let energy = workout.statistics(for: HKQuantityType(.activeEnergyBurned))?.sumQuantity()?
            .doubleValue(for: .kilocalorie())
        let elevation = (workout.metadata?[HKMetadataKeyElevationAscended] as? HKQuantity)?.doubleValue(for: .meter())
        return HealthReadWorkout(
            id: workout.uuid.uuidString.lowercased(),
            title: nil,
            activity: activityName(workout.workoutActivityType),
            start: workout.startDate,
            end: workout.endDate,
            duration: workout.duration,
            distance: workout.totalDistance?.doubleValue(for: .meter()),
            energy: energy,
            elevationGain: elevation.flatMap { (0...20_000).contains($0) ? $0 : nil },
            heartRateAverage: average.flatMap { $0 > 0 && $0 <= 300 ? $0 : nil },
            heartRateMaximum: maximum.flatMap { $0 > 0 && $0 <= 300 ? $0 : nil },
            timezone: workout.metadata?[HKMetadataKeyTimeZone] as? String ?? TimeZone.current.identifier
        )
    }

    private static func activityName(_ activity: HKWorkoutActivityType) -> String {
        switch activity {
        case .running: "Running"
        case .walking: "Walking"
        case .cycling: "Cycling"
        case .swimming: "Swimming"
        case .hiking: "Hiking"
        case .yoga: "Yoga"
        case .traditionalStrengthTraining, .functionalStrengthTraining: "Strength training"
        case .highIntensityIntervalTraining: "Interval training"
        default: "Workout"
        }
    }

    // MARK: Opaque local anchors

    private static func unarchiveAnchor(_ data: Data?) throws -> HKQueryAnchor? {
        guard let data else { return nil }
        guard let anchor = try? NSKeyedUnarchiver.unarchivedObject(ofClass: HKQueryAnchor.self, from: data) else {
            throw HealthReadFailure(.cursorExpired, "The HealthKit anchor is no longer decodable")
        }
        return anchor
    }

    private static func decodeRecordAnchor(_ text: String?, prefix: String = "hkr1.") throws -> Data? {
        guard let text else { return nil }
        guard text.hasPrefix(prefix), let data = decodeBase64URL(String(text.dropFirst(prefix.count))) else {
            throw HealthReadFailure(.cursorExpired, "The HealthKit page cursor is invalid")
        }
        return data
    }

    private static func encodeRecordAnchor(_ data: Data?, prefix: String = "hkr1.") -> String? {
        guard let data else { return nil }
        return prefix + encodeBase64URL(data)
    }

    private struct ChangeToken {
        let anchor: Data
        let start: Date
        let end: Date
    }

    private static func encodeChangeAnchor(_ data: Data?, start: Date, end: Date) -> String {
        // HealthKit always supplies the next anchor. If a future SDK does not, an empty anchor is not substituted:
        // callers receive unavailable rather than silently restarting the change stream.
        let anchor = data ?? Data()
        return "hkc1." + encodeBase64URL(anchor) + "." +
            encodeBase64URL(Data(DeviceRelayTime.string(start).utf8)) + "." +
            encodeBase64URL(Data(DeviceRelayTime.string(end).utf8))
    }

    private static func decodeChangeToken(_ text: String) -> ChangeToken? {
        let parts = text.split(separator: ".", omittingEmptySubsequences: false)
        guard parts.count == 4, parts[0] == "hkc1",
              let anchor = decodeBase64URL(String(parts[1])),
              let startData = decodeBase64URL(String(parts[2])),
              let endData = decodeBase64URL(String(parts[3])),
              let startText = String(data: startData, encoding: .utf8),
              let endText = String(data: endData, encoding: .utf8),
              let start = DeviceRelayTime.parse(startText), let end = DeviceRelayTime.parse(endText) else { return nil }
        return ChangeToken(anchor: anchor, start: start, end: end)
    }

    private static func encodeBase64URL(_ data: Data) -> String {
        data.base64EncodedString().replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_").replacingOccurrences(of: "=", with: "")
    }

    private static func decodeBase64URL(_ text: String) -> Data? {
        var base64 = text.replacingOccurrences(of: "-", with: "+").replacingOccurrences(of: "_", with: "/")
        while base64.count % 4 != 0 { base64 += "=" }
        return Data(base64Encoded: base64)
    }
}
#endif
