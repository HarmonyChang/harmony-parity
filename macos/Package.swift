// swift-tools-version: 5.10
import PackageDescription

let package = Package(
    name: "HarmonyParityApp",
    platforms: [
        .macOS(.v14)
    ],
    products: [
        .executable(name: "HarmonyParity", targets: ["HarmonyParityApp"])
    ],
    targets: [
        .executableTarget(
            name: "HarmonyParityApp",
            path: "Sources/HarmonyParityApp"
        )
    ]
)
