import AppKit

/// The console's colours, so the app and the pages it shows are one thing.
func shade(_ light: Int, _ dark: Int) -> NSColor {
    NSColor(name: nil) { appearance in
        let hex = appearance.bestMatch(from: [.aqua, .darkAqua]) == .darkAqua ? dark : light
        return NSColor(srgbRed: CGFloat(hex >> 16) / 255, green: CGFloat(hex >> 8 & 255) / 255, blue: CGFloat(hex & 255) / 255, alpha: 1)
    }
}

enum Look {
    static let paper = shade(0xFFFFFF, 0x161617)
    static let tile = shade(0xE8E8E8, 0x333334)
    static let fish = shade(0x6E6E73, 0xA5A5AA)
    static let red = shade(0xC4271B, 0xFF7D72)
}

/// The person's own accent colour as #rrggbb, for the page.
@MainActor
func accentHex(_ appearance: NSAppearance) -> String {
    var hex = "#007aff"
    appearance.performAsCurrentDrawingAppearance {
        guard let color = NSColor.controlAccentColor.usingColorSpace(.sRGB) else { return }
        let parts = [color.redComponent, color.greenComponent, color.blueComponent].map { Int((min(max($0, 0), 1) * 255).rounded()) }
        hex = String(format: "#%02x%02x%02x", parts[0], parts[1], parts[2])
    }
    return hex
}
