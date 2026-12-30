// swift-tools-version: 6.2
import PackageDescription

let package = Package(
    name: "PersonaChat",
    platforms: [.iOS(.v18), .macOS(.v15), .visionOS(.v26)],
    products: [.library(name: "PersonaChat", targets: ["PersonaChat"])],
    targets: [
        .target(name: "PersonaChat"),
        .testTarget(name: "PersonaChatTests", dependencies: ["PersonaChat"]),
    ]
)
