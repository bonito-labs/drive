import AppKit
import Testing
import WebKit
@testable import Bonito

/// None of these windows is ever put on the screen.
@MainActor @Suite struct WindowTests {
    private let window: PageWindow
    private let page = PageView(frame: .zero, configuration: WKWebViewConfiguration())

    init() {
        _ = NSApplication.shared
        window = PageWindow(contentRect: NSRect(x: 0, y: 0, width: 900, height: 600))
        window.isReleasedWhenClosed = false
        page.frame = window.contentView!.bounds
        page.autoresizingMask = [.width, .height]
        window.contentView!.addSubview(page)
    }

    private var frame: NSView { window.contentView!.superview! }

    private func expectButtonsInPlace(_ after: String) {
        window.layoutIfNeeded()
        let buttons = [NSWindow.ButtonType.closeButton, .miniaturizeButton, .zoomButton].map { window.standardWindowButton($0)! }
        let places = buttons.map { $0.convert($0.bounds, to: nil) }
        #expect(places[0].minX == 20, "\(after)")
        #expect(places[0].maxX < places[1].minX && places[1].maxX < places[2].minX, "\(after)")
        for place in places { #expect(abs(window.frame.height - place.midY - 22) <= 0.5, "\(after): \(place)") }
    }

    @Test func buttonsStandOverTheSidebarAndStayThere() {
        expectButtonsInPlace("made")
        window.setFrame(NSRect(x: 10, y: 10, width: 1300, height: 820), display: true)
        expectButtonsInPlace("made larger")
        window.setFrame(NSRect(x: 10, y: 10, width: 640, height: 400), display: true)
        expectButtonsInPlace("made smaller")
        window.title = "Another"
        window.appearance = NSAppearance(named: .darkAqua)
        expectButtonsInPlace("dark")
    }

    @Test func pressesAtTheTopReachThePage() {
        window.layoutIfNeeded()
        #expect(page.frame == frame.bounds)
        // The outermost points belong to resizing.
        for x in [100, 200, 300, 870] as [CGFloat] {
            for down in [6, 22, 43, 60] as [CGFloat] {
                let hit = frame.hitTest(NSPoint(x: x, y: window.frame.height - down))
                #expect(hit?.isDescendant(of: page) == true, "\(x), \(down) from the top: \(String(describing: hit))")
            }
        }
        let close = window.standardWindowButton(.closeButton)!
        let hit = frame.hitTest(close.convert(NSPoint(x: close.bounds.midX, y: close.bounds.midY), to: frame))
        #expect(hit?.isDescendant(of: close) == true)
    }

    @Test func thePageSaysWhereTheWindowIsDragged() {
        #expect(!page.mouseDownCanMoveWindow)
    }

    @Test func accentIsAColourThePageCanRead() {
        for name in [NSAppearance.Name.aqua, .darkAqua] {
            #expect(accentHex(NSAppearance(named: name)!).wholeMatch(of: /#[0-9a-f]{6}/) != nil)
        }
    }
}
