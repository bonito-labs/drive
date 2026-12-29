import AppKit
import SwiftUI
import Testing
@testable import Bonito

private let folder = ProcessInfo.processInfo.environment["BONITO_SHOTS"].map { URL(filePath: $0, directoryHint: .isDirectory) }

private func bitmap(_ size: NSSize) -> NSBitmapImageRep {
    let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: Int(size.width * 2), pixelsHigh: Int(size.height * 2),
                               bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false,
                               colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
    rep.size = size
    return rep
}

private func save(_ rep: NSBitmapImageRep, _ name: String) throws {
    try rep.representation(using: .png, properties: [:])!.write(to: folder!.appending(path: "w2-mac-\(name).png"))
}

/// Draws views without ever putting a window on the screen.
@MainActor @Suite(.enabled(if: folder != nil, "set BONITO_SHOTS to a folder")) struct ShotsTests {
    @Test(arguments: [("aqua", NSAppearance.Name.aqua), ("dark", .darkAqua)])
    func firstRun(tag: String, appearance: NSAppearance.Name) throws {
        _ = NSApplication.shared
        let states: [(String, (SetupModel) -> Void)] = [
            ("setup", { _ in }),
            ("setup-error", { $0.link = "https://nas.example:7421/join#abc"; $0.error = "This invite has already been used or has expired. Ask for a new one." }),
            ("setup-progress", { $0.progress = "Starting your drive…" }),
            ("setup-done", { $0.stage = .ready(drive: "Field notes", folder: "/x") }),
            ("setup-misplaced", { $0.stage = .misplaced }),
        ]
        for (name, prepare) in states {
            let model = SetupModel()
            prepare(model)
            let host = NSHostingView(rootView: SetupView(model: model).environment(\.controlActiveState, .key))
            host.frame.size = host.fittingSize
            let window = NSWindow(contentRect: host.frame, styleMask: [.borderless], backing: .buffered, defer: false)
            window.appearance = NSAppearance(named: appearance)
            window.contentView = host
            host.layoutSubtreeIfNeeded()
            RunLoop.current.run(until: Date(timeIntervalSinceNow: 0.2))
            let rep = bitmap(host.bounds.size)
            host.cacheDisplay(in: host.bounds, to: rep)
            try save(rep, "\(name)-\(tag == "aqua" ? "light" : "dark")")
        }
    }
}
