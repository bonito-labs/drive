import AppKit
import BonitoKit

// Usage: MakeIcon FOLDER.iconset
let folder = URL(filePath: CommandLine.arguments[1])
try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)

for points in [16, 32, 128, 256, 512] {
    for scale in [1, 2] {
        let pixels = points * scale
        let context = CGContext(data: nil, width: pixels, height: pixels, bitsPerComponent: 8, bytesPerRow: 0,
                                space: CGColorSpace(name: CGColorSpace.sRGB)!, bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)!
        // Drawn on the 1024 grid of macOS icons, y down.
        context.translateBy(x: 0, y: CGFloat(pixels))
        context.scaleBy(x: CGFloat(pixels) / 1024, y: -CGFloat(pixels) / 1024)
        let tile = CGPath(roundedRect: CGRect(x: 100, y: 100, width: 824, height: 824), cornerWidth: 186, cornerHeight: 186, transform: nil)
        context.addPath(tile)
        context.setFillColor(CGColor(gray: 0, alpha: 1))
        context.fillPath()
        context.setFillColor(CGColor(gray: 1, alpha: 1))
        context.translateBy(x: 224, y: 260)
        context.scaleBy(x: 36, y: 36)
        context.addPath(Mark.body)
        context.fillPath(using: .evenOdd)
        let png = NSBitmapImageRep(cgImage: context.makeImage()!).representation(using: .png, properties: [:])!
        try png.write(to: folder.appending(path: "icon_\(points)x\(points)\(scale == 2 ? "@2x" : "").png"))
    }
}
