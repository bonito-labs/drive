import AppKit
import BonitoKit

/// A menu item that does what its closure says.
private final class Item: NSMenuItem {
    private var run: () -> Void = {}

    convenience init(_ title: String, key: String = "", _ run: @escaping () -> Void) {
        self.init(title: title, action: #selector(fire), keyEquivalent: key)
        self.run = run
        target = self
    }

    @objc private func fire() { run() }
}

enum DriveCommand: Equatable {
    case open(String?), showInFinder, putIn, takeOut
}

/// Only the status line changes while the menu is open. A later failure needs its own details row.
struct DropFeedback {
    var error: String? { didSet { listed = false } }
    private var listed = false

    mutating func didList(_ need: Need) {
        if need.kind == .drop { listed = true }
    }

    mutating func menuClosed() {
        if listed { error = nil }
    }
}

extension NSMenu {
    private func group(_ title: String) -> NSMenu {
        let entry = NSMenuItem(title: title, action: nil, keyEquivalent: "")
        let sub = NSMenu(title: title)
        entry.submenu = sub
        addItem(entry)
        return sub
    }

    func addDrives(_ drives: [DriveRef], hidden: Set<String>, perform: @escaping (DriveRef, DriveCommand) -> Void) {
        let single = drives.count == 1
        for (drive, title) in zip(drives, DriveRef.titles(drives)) {
            let menu = single ? self : group(title)
            menu.addItem(Item(single ? "Open \(title)" : "Open", key: single ? "o" : "") {
                perform(drive, .open(single ? nil : "files"))
            })
            if drive.folder != nil {
                let finder = Item("Show in Finder", key: single ? "f" : "") { perform(drive, .showInFinder) }
                finder.keyEquivalentModifierMask = [.command, .option]
                menu.addItem(finder)
            }
            if hidden.contains(drive.key) {
                menu.addItem(Item("Put in Finder") { perform(drive, .putIn) })
            } else if !single {
                menu.addItem(Item("Take Out of Finder") { perform(drive, .takeOut) })
            }
            // Sharing always belongs to the drive whose menu the person chose.
            if !single { menu.addItem(.separator()) }
            let sharing = single ? menu.group("Sharing") : menu
            sharing.addItem(Item("Invite Someone…") { perform(drive, .open("people")) })
            sharing.addItem(Item("Connect an Agent…") { perform(drive, .open("access")) })
        }
    }
}

extension AppDelegate: NSMenuDelegate {
    func menuNeedsUpdate(_ menu: NSMenu) {
        menu.removeAllItems()
        let line = NSMenuItem(title: shown.line, action: nil, keyEquivalent: "")
        line.isEnabled = false
        menu.addItem(line)
        if let text = shown.noticeLine {
            let notice = NSMenuItem(title: text, action: nil, keyEquivalent: "")
            notice.isEnabled = false
            notice.toolTip = shown.notice
            menu.addItem(notice)
        }
        for need in shown.needs {
            menu.addItem(Item(need.text.hasSuffix("…") ? need.text : "\(need.text)…") { [weak self] in self?.follow(need) })
            dropFeedback.didList(need)
        }
        if let added {
            menu.addItem(Item("Show \(added.name)") { [weak self] in self?.open("files", path: added.path, on: added.drive) })
        }
        menu.addItem(.separator())
        let drives = drives
        menu.addDrives(drives, hidden: settings.hidden) { [weak self] drive, command in
            switch command {
            case .open(let page): self?.open(page, on: drive)
            case .showInFinder: self?.showInFinder(drive)
            case .putIn: self?.putIn(drive)
            case .takeOut: self?.takeOut(drive)
            }
        }
        if !drives.isEmpty { menu.addItem(.separator()) }
        // On a disk image there is nothing to set up, and nothing that may start at login.
        if setup.stage != .misplaced {
            menu.addItem(Item("Add a Drive or Join…") { [weak self] in self?.showSetup() })
            menu.addItem(.separator())
            let on = loginOn
            let login = Item("Open at Login") { [weak self] in self?.setLogin(!on) }
            login.state = on ? .on : .off
            menu.addItem(login)
            // Only for those whose quitting concerns others.
            if sharedServer {
                let stays = settings.quitStops == false
                let keep = Item("Keep Running After Quitting") { [weak self] in self?.keepRunning(!stays) }
                keep.state = stays ? .on : .off
                menu.addItem(keep)
            }
        }
    }

    func menuWillOpen(_ menu: NSMenu) { openMenu = menu }

    func menuDidClose(_ menu: NSMenu) {
        openMenu = nil
        menuWasSeen()
    }
}
