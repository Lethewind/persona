// swift-tools-version: 6.2
import PackageDescription

let package = Package(
    name: "PersonaAssistant",
    platforms: [.iOS(.v18), .macOS(.v15), .visionOS(.v26)],
    products: [.library(name: "PersonaAssistant", targets: ["PersonaAssistant"])],
    targets: [
        .target(name: "PersonaAssistant"),
        .testTarget(name: "PersonaAssistantTests", dependencies: ["PersonaAssistant"]),
    ]
)
