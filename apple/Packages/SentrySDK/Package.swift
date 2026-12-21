// swift-tools-version: 6.2
// SentrySDK: the official Sentry SDK for the iOS app (#35649, docs/apple/ios.md "Sentry SDK"), as its own release's static
// Sentry.xcframework. Not the sentry-cocoa package itself: its manifest declares seven prebuilt frameworks, and Swift
// Package Manager downloads all of them (about 914 MB of zips for 9.37.1) plus a clone of the repository for every new
// build directory; this one is 88 MB. The URL and checksum are Sentry's own for 9.37.1 (its Package.swift): a new
// release is taken on purpose, by changing both.
import PackageDescription

let package = Package(
    name: "SentrySDK",
    platforms: [.iOS(.v18)],
    products: [
        .library(name: "Sentry", targets: ["Sentry"])
    ],
    targets: [
        .binaryTarget(
            name: "Sentry",
            url: "https://github.com/getsentry/sentry-cocoa/releases/download/9.37.1/Sentry.xcframework.zip",
            checksum: "22174ed89b687008810ccdd19a9c717eb960eefe5a1796deea90dcae08d448d8"
        )
    ]
)
