import Foundation
import Testing
@testable import Persona
import PersonaModuleAPI

/// Regression for #36137: adding `MessageProcessBlock.backgroundActivity` without a title branch made the
/// exhaustive `MessageProcessBlock.title` switch in MessageProcessLayoutSettings.swift fail the iOS build
/// (the one-line compile fix landed as #36203). These tests pin the complete title mapping so a future process
/// block cannot ship untitled.
@MainActor struct MessageProcessBlockTitleTests {
    @Test func backgroundActivityUsesTheExistingTrilingualCatalogKey() {
        #expect(MessageProcessBlock.backgroundActivity.title.key == "Background activity")
    }

    @Test func everyProcessBlockResolvesToANonEmptySettingsTitle() {
        #expect(!MessageProcessBlock.allCases.isEmpty)
        for block in MessageProcessBlock.allCases {
            let resolved = String(localized: block.title)
            #expect(!resolved.isEmpty, "\(block) must have a settings title")
        }
    }
}
