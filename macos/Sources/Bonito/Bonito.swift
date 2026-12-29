import AppKit

@main
enum Bonito {
    @MainActor static func main() {
        let app = NSApplication.shared
        let delegate = AppDelegate()
        app.delegate = delegate
        app.setActivationPolicy(delegate.mode.quiet ? .accessory : .regular)
        app.mainMenu = mainMenu(delegate)
        app.run()
    }

    @MainActor static func mainMenu(_ delegate: AppDelegate) -> NSMenu {
        let bar = NSMenu()
        for (title, items) in [
            ("Bonito Drive", [("Settings…", #selector(AppDelegate.showSettings(_:)), ","),
                              ("Quit Bonito Drive", #selector(NSApplication.terminate(_:)), "q")]),
            ("Edit", [("Undo", Selector(("undo:")), "z"), ("Redo", Selector(("redo:")), "Z"), ("Cut", #selector(NSText.cut(_:)), "x"),
                      ("Copy", #selector(NSText.copy(_:)), "c"), ("Paste", #selector(NSText.paste(_:)), "v"),
                      ("Select All", #selector(NSText.selectAll(_:)), "a")]),
            ("Window", [("Minimize", #selector(NSWindow.performMiniaturize(_:)), "m"), ("Close", #selector(NSWindow.performClose(_:)), "w")]),
        ] {
            let menu = NSMenu(title: title)
            for (name, action, key) in items { menu.addItem(withTitle: name, action: action, keyEquivalent: key) }
            if title == "Bonito Drive" {
                menu.items.first?.target = delegate
                menu.insertItem(.separator(), at: 1)
            }
            let item = NSMenuItem()
            item.submenu = menu
            bar.addItem(item)
        }
        let drives = NSMenu(title: "Drive")
        drives.autoenablesItems = false
        drives.delegate = delegate
        let item = NSMenuItem()
        item.submenu = drives
        bar.insertItem(item, at: 1)
        return bar
    }
}
