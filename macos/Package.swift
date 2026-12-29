// swift-tools-version:6.0
import PackageDescription

let package = Package(
    name: "Bonito",
    platforms: [.macOS(.v14)],
    targets: [
        .target(name: "BonitoKit"),
        .executableTarget(name: "Bonito", dependencies: ["BonitoKit"]),
        .executableTarget(name: "MakeIcon", dependencies: ["BonitoKit"]),
        .testTarget(name: "BonitoTests", dependencies: ["Bonito", "BonitoKit"]),
    ]
)
