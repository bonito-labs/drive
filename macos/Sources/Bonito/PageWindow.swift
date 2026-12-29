import AppKit
import WebKit

/// A window without a title bar of its own: the page fills it, and the window's buttons stand over the page's sidebar.
final class PageWindow: NSWindow {
    static let barHeight: CGFloat = 44
    static let firstButton: CGFloat = 20

    init(contentRect: NSRect) {
        super.init(contentRect: contentRect, styleMask: [.titled, .closable, .miniaturizable, .resizable, .fullSizeContentView],
                   backing: .buffered, defer: false)
        titlebarAppearsTransparent = true
        titleVisibility = .hidden
        titlebarSeparatorStyle = .none
        placeButtons()
    }

    /// AppKit puts the buttons back whenever it lays the window out.
    override func layoutIfNeeded() {
        super.layoutIfNeeded()
        placeButtons()
    }

    private func placeButtons() {
        let buttons = [NSWindow.ButtonType.closeButton, .miniaturizeButton, .zoomButton].compactMap(standardWindowButton)
        // In full screen the bar belongs to another window and comes down from the top.
        guard !styleMask.contains(.fullScreen), buttons.count == 3, let bar = buttons[0].superview?.superview, let frame = bar.superview else { return }
        let wanted = NSRect(x: 0, y: frame.bounds.height - Self.barHeight, width: frame.bounds.width, height: Self.barHeight)
        if bar.frame != wanted { bar.frame = wanted }
        let step = buttons[1].frame.minX - buttons[0].frame.minX
        for (index, button) in buttons.enumerated() {
            let origin = NSPoint(x: Self.firstButton + CGFloat(index) * step, y: (Self.barHeight - button.frame.height) / 2)
            if button.frame.origin != origin { button.setFrameOrigin(origin) }
        }
    }

    /// What the person chose in System Settings for a double click on a title bar.
    func titleBarDoubleClick() {
        switch UserDefaults.standard.string(forKey: "AppleActionOnDoubleClick") {
        case "Minimize": performMiniaturize(nil)
        case "None": break
        default: performZoom(nil)
        }
    }
}

final class PageView: WKWebView {
    private var press: NSEvent?

    /// The page says itself where the window may be dragged.
    override var mouseDownCanMoveWindow: Bool { false }

    override func mouseDown(with event: NSEvent) {
        press = event
        // With no page yet there is nothing that could ask.
        if url == nil && convert(event.locationInWindow, from: nil).y < PageWindow.barHeight { dragWindow() }
        super.mouseDown(with: event)
    }

    /// The page asks a moment after the press, when the button may be up again.
    func dragWindow() {
        guard let press, NSEvent.pressedMouseButtons & 1 == 1 else { return }
        self.press = nil
        window?.performDrag(with: press)
    }
}
