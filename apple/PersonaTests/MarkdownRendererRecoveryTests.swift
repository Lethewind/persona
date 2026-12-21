import Foundation
import SwiftUI
import Testing
import UIKit
import WebKit
@testable import Persona

@MainActor @Suite(.serialized, .timeLimit(.minutes(1)))
struct MarkdownRendererRecoveryTests {
    enum Stage: CaseIterable, Sendable {
        case load, render, snapshot
    }

    @MainActor private final class Page: MarkdownRenderPage {
        let image = UIGraphicsImageRenderer(size: CGSize(width: 2, height: 2)).image { _ in }
        let blockedStage: Stage?
        var firstFailure: MarkdownRenderer.Failure?
        var onTermination: (() -> Void)?
        var completeBlockedStage: (() -> Void)?
        private(set) var renderSources: [String] = []
        private(set) var discardCount = 0

        init(blocking stage: Stage? = nil, firstFailure: MarkdownRenderer.Failure? = nil) {
            blockedStage = stage
            self.firstFailure = firstFailure
        }

        func load(_ complete: @escaping (Result<Void, MarkdownRenderer.Failure>) -> Void) {
            completeOrHold(.load) { complete(.success(())) }
        }

        func render(_ kind: MarkdownRenderer.Kind, _ source: String, dark: Bool, points: CGFloat,
                    completion: @escaping (Result<MarkdownRenderer.Drawing, MarkdownRenderer.Failure>) -> Void) {
            renderSources.append(source)
            if let firstFailure {
                self.firstFailure = nil
                completion(.failure(firstFailure))
            } else {
                completeOrHold(.render) { completion(.success(.init(rect: CGRect(x: 0, y: 0, width: 2, height: 2)))) }
            }
        }

        func snapshot(_ rect: CGRect, completion: @escaping (Result<UIImage, MarkdownRenderer.Failure>) -> Void) {
            completeOrHold(.snapshot) { [image] in completion(.success(image)) }
        }

        func discard() { discardCount += 1 }

        private func completeOrHold(_ stage: Stage, complete: @escaping () -> Void) {
            if stage == blockedStage {
                completeBlockedStage = complete
            } else {
                complete()
            }
        }
    }

    @MainActor private final class Attempt {
        private(set) var result: Result<UIImage, any Error>?
        private var task: Task<Void, Never>?

        init(_ renderer: MarkdownRenderer, _ source: String, cancellable: Bool = false) {
            task = Task { [weak self] in
                do {
                    let image = try await renderer.image(.mermaid, source, dark: false, points: 14, cancellable: cancellable)
                    self?.result = .success(image)
                } catch {
                    self?.result = .failure(error)
                }
            }
        }

        func cancel() { task?.cancel() }
    }

    @Test(arguments: Stage.allCases)
    func timeoutDiscardsPageAndReleasesQueue(stage: Stage) async throws {
        let stalled = Page(blocking: stage)
        let replacement = Page(blocking: stage)
        let renderer = renderer(pages: [stalled, replacement], timeout: .milliseconds(700))
        let first = Attempt(renderer, "graph TD; A-->B")
        try await waitUntil("the first page entered the stalled stage") { stalled.completeBlockedStage != nil }
        let queued = Attempt(renderer, "graph TD; C-->D")

        let error = try await failure(of: first)
        #expect(error.isRetryable)
        #expect(stalled.discardCount == 1)
        try await waitUntil("the queued draw entered the same stage on the replacement") {
            replacement.completeBlockedStage != nil
        }
        // A timed-out callback can still arrive after the replacement has started the same operation.
        stalled.completeBlockedStage?()
        replacement.completeBlockedStage?()
        let result = try await result(of: queued)
        #expect(try result.get() === replacement.image)
        #expect(replacement.renderSources == ["graph TD; C-->D"])
        #expect(replacement.discardCount == 0)
    }

    @Test func terminationInterruptsTheActiveDrawAndRebuildsThePage() async throws {
        let stalled = Page(blocking: .render)
        let replacement = Page()
        let renderer = renderer(pages: [stalled, replacement], timeout: .seconds(10))
        let source = "graph TD; A-->B"
        let first = Attempt(renderer, source)
        try await waitUntil("the first page is rendering") { stalled.completeBlockedStage != nil }
        let terminated = try #require(stalled.onTermination)
        let queued = Attempt(renderer, "graph TD; C-->D")
        terminated()

        let error = try await failure(of: first)
        #expect(error.isRetryable)
        #expect(stalled.discardCount == 1)
        #expect(try await result(of: queued).get() === replacement.image)
        // A termination notice from the old process cannot invalidate the replacement page.
        terminated()
        #expect(try await result(of: Attempt(renderer, source)).get() === replacement.image)
        #expect(replacement.discardCount == 0)
        #expect(replacement.renderSources == ["graph TD; C-->D", source])
    }

    @Test func webKitPageRetainsDelegateAndForwardsContentProcessExit() async throws {
        try await waitUntil("the test host has a window for WebKit") {
            UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.contains { !$0.windows.isEmpty }
        }
        let page = try WebKitMarkdownRenderPage()
        defer { page.discard() }
        var exitCount = 0
        page.onTermination = { exitCount += 1 }
        let delegate = try #require(page.webView.navigationDelegate)
        try #require(delegate.responds(to: #selector(WKNavigationDelegate.webViewWebContentProcessDidTerminate(_:))))
        // Inject the public delegate event directly without depending on a system process kill.
        delegate.webViewWebContentProcessDidTerminate?(page.webView)
        #expect(exitCount == 1)
    }

    @Test func temporaryFailureDoesNotPreventRenderingTheSameSourceAgain() async throws {
        let transient = MarkdownRenderer.Failure(message: "Temporary script load failure", isRetryable: true)
        let first = Page(firstFailure: transient)
        let replacement = Page()
        let renderer = renderer(pages: [first, replacement])
        let source = "graph TD; A-->B"

        let error = try await failure(of: Attempt(renderer, source))
        #expect(error.isRetryable)
        let retry = try await result(of: Attempt(renderer, source)).get()
        #expect(retry === first.image || retry === replacement.image)
        #expect(first.renderSources + replacement.renderSources == [source, source])
    }

    @Test func permanentFailureIsCachedForTheSameSource() async throws {
        let syntax = MarkdownRenderer.Failure(message: "Syntax error", isRetryable: false)
        let page = Page(firstFailure: syntax)
        let renderer = renderer(pages: [page])
        let source = "graph TD; A--"

        for _ in 0..<2 {
            let error = try await failure(of: Attempt(renderer, source))
            #expect(error.message == syntax.message)
            #expect(!error.isRetryable)
        }
        #expect(page.renderSources == [source])
    }

    @Test func cancellingAWaitingBlockDoesNotRenderItOrInterruptTheActiveDraw() async throws {
        let page = Page(blocking: .load)
        let renderer = renderer(pages: [page])
        let active = Attempt(renderer, "graph TD; A-->B")
        try await waitUntil("the active draw is waiting for its page") { page.completeBlockedStage != nil }
        let since = Date.now
        let cancelled = Attempt(renderer, "graph TD; C-->D", cancellable: true)
        try await waitUntil("the second request started waiting") { FullPageLoads.shared.pending(since: since) > 0 }
        cancelled.cancel()

        let cancellation = try await result(of: cancelled)
        #expect(throws: CancellationError.self) { try cancellation.get() }
        page.completeBlockedStage?()
        #expect(try await result(of: active).get() === page.image)
        #expect(page.renderSources == ["graph TD; A-->B"])
        #expect(page.discardCount == 0)
    }

    @Test func cancellingOneWaiterKeepsTheDrawingForAnotherWaiter() async throws {
        let page = Page(blocking: .render)
        let renderer = renderer(pages: [page])
        let source = "graph TD; A-->B"
        let first = Attempt(renderer, source, cancellable: true)
        try await waitUntil("the shared draw started") { page.completeBlockedStage != nil }
        let since = Date.now
        let second = Attempt(renderer, source, cancellable: true)
        try await waitUntil("the second waiter requested the same source") { FullPageLoads.shared.pending(since: since) > 0 }
        first.cancel()

        let cancellation = try await result(of: first)
        #expect(throws: CancellationError.self) { try cancellation.get() }
        page.completeBlockedStage?()
        #expect(try await result(of: second).get() === page.image)
        #expect(page.renderSources == [source])
        #expect(page.discardCount == 0)
    }

    @Test(arguments: [true, false])
    func blockOffersRetryOnlyForTemporaryFailure(isRetryable: Bool) async throws {
        try accessibilityAutomation(true)
        defer { try? accessibilityAutomation(false) }
        let failure = MarkdownRenderer.Failure(message: "Fixture failure", isRetryable: isRetryable)
        let first = Page(firstFailure: failure)
        let replacement = Page()
        let renderer = renderer(pages: [first, replacement])
        let source = "graph TD; A-->B"
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        defer { window.isHidden = true }
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 300)
        window.rootViewController = UIHostingController(rootView: RenderedBlock(kind: .mermaid, source: source, renderer: renderer) {
            Text(verbatim: source).accessibilityIdentifier("markdown-source-fixture")
        })
        window.isHidden = false
        window.layoutIfNeeded()

        try await waitUntil("failed block shows its source") { element("markdown-source-fixture", in: window) != nil }
        if isRetryable {
            let retry = try #require(element("rendered-markdown-retry", in: window))
            #expect(retry.traits.contains(.button))
            try #require(retry.object.accessibilityActivate())
            try await waitUntil("one tap draws the diagram again") { element("rendered-mermaid", in: window) != nil }
            #expect(element("markdown-source-fixture", in: window) == nil)
            #expect(first.renderSources + replacement.renderSources == [source, source])
        } else {
            #expect(element("rendered-markdown-retry", in: window) == nil)
            #expect(first.renderSources == [source])
        }
    }

    private func renderer(pages: [Page], timeout: Duration = .seconds(15)) -> MarkdownRenderer {
        var remaining = pages[...]
        return MarkdownRenderer(timeout: timeout, cacheDirectory: URL(fileURLWithPath: "/dev/null", isDirectory: true)) {
            let page = remaining.popFirst()
            return try #require(page, "unexpected replacement page")
        }
    }

    private func result(of attempt: Attempt) async throws -> Result<UIImage, any Error> {
        try await waitUntil("the draw completed") { attempt.result != nil }
        return try #require(attempt.result)
    }

    private func failure(of attempt: Attempt) async throws -> MarkdownRenderer.Failure {
        switch try await result(of: attempt) {
        case .failure(let error):
            return try #require(error as? MarkdownRenderer.Failure)
        case .success:
            throw UnexpectedSuccess()
        }
    }

    private struct UnexpectedSuccess: Error {}

    private func waitUntil(_ description: String, _ condition: () -> Bool) async throws {
        let deadline = ContinuousClock.now + .seconds(2)
        while !condition(), ContinuousClock.now < deadline { try await Task.sleep(for: .milliseconds(10)) }
        try #require(condition(), "\(description)")
    }

    private func element(_ id: String, in window: UIWindow) -> RuntimeCLI.Element? {
        RuntimeCLI.elements(matching: ["id": id]).first { RuntimeCLI.view(of: $0.object)?.window === window }
    }

    private func accessibilityAutomation(_ enabled: Bool) throws {
        let library = try #require(dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW))
        defer { dlclose(library) }
        let set = try #require(dlsym(library, "_AXSSetAutomationEnabled"))
        typealias SetEnabled = @convention(c) (Int32) -> Void
        unsafeBitCast(set, to: SetEnabled.self)(enabled ? 1 : 0)
    }
}
