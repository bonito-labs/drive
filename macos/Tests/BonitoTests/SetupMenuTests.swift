import AppKit
import Testing
@testable import Bonito
@testable import BonitoKit

@MainActor @Suite struct SetupMenuTests {
    @Test func switchingTasksKeepsDraftsAndClearsUnrelatedErrors() {
        let setup = SetupModel()
        setup.name = "Field notes"
        setup.link = "https://example.test/join#invite"
        setup.ownName = "Taylor"
        setup.error = "That name is taken."
        #expect(setup.joining)
        setup.joining = false
        #expect(setup.error == nil)
        #expect(setup.name == "Field notes")
        setup.joining = true
        #expect(setup.link == "https://example.test/join#invite")
        #expect(setup.ownName == "Taylor")
        setup.ask(signIn: "Studio")
        #expect(setup.signIn == "Studio" && setup.joining)
        #expect(setup.link.isEmpty && setup.ownName == nil)
        setup.ask(signIn: nil)
        #expect(setup.signIn == nil && !setup.joining)
    }

    @Test func returnRunsOnlyTheVisibleAction() throws {
        _ = NSApplication.shared
        for joining in [false, true] {
            let setup = SetupModel()
            if joining { setup.link = "https://example.test/join#invite" }
            var calls: [String] = []
            setup.start = { _ in calls.append("start") }
            setup.join = { _, _ in calls.append("join") }
            let window = setupPanel(SetupView(model: setup))
            defer { window.close() }
            window.contentView?.layoutSubtreeIfNeeded()
            let key = try #require(NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: [], timestamp: 0,
                                                    windowNumber: window.windowNumber, context: nil, characters: "\r",
                                                    charactersIgnoringModifiers: "\r", isARepeat: false, keyCode: 36))
            #expect(window.performKeyEquivalent(with: key))
            #expect(calls == [joining ? "join" : "start"])
        }
    }

    @Test func sharingUsesTheChosenDriveWhenNamesMatch() throws {
        _ = NSApplication.shared
        let status = AppStatus(servers: [
            .init(name: "Home", url: "https://home.test", drives: [.init(id: "one", name: "Notes")]),
            .init(name: "Studio", url: "https://studio.test", drives: [.init(id: "two", name: "Notes")]),
        ])
        let menu = NSMenu()
        var opened: [String] = []
        menu.addDrives(DriveRef.all(status), hidden: []) { drive, command in
            if case .open(let page) = command { opened.append("\(drive.key)/\(page ?? "")") }
        }
        #expect(menu.items.map(\.title) == ["Notes (Home)", "Notes (Studio)"])
        let studio = try #require(menu.item(withTitle: "Notes (Studio)")?.submenu)
        for title in ["Open", "Invite Someone…", "Connect an Agent…"] {
            let item = try #require(studio.item(withTitle: title))
            studio.performActionForItem(at: studio.index(of: item))
        }
        #expect(opened == ["Studio/two/files", "Studio/two/people", "Studio/two/access"])
    }

    @Test func singleDriveKeepsShortcutsAndGroupsSharing() throws {
        _ = NSApplication.shared
        let status = AppStatus(servers: [.init(name: "Mac", url: "https://mac.test", drives: [.init(id: "one", name: "Notes")])],
                               mounts: [.init(server: "Mac", drive: "Notes", id: "one", folder: "/notes")])
        let menu = NSMenu()
        var actions: [DriveCommand] = []
        menu.addDrives(DriveRef.all(status), hidden: []) { _, action in actions.append(action) }
        #expect(menu.items.map(\.title) == ["Open Notes", "Show in Finder", "Sharing"])
        #expect(menu.items.map(\.keyEquivalent) == ["o", "f", ""])
        let sharing = try #require(menu.item(withTitle: "Sharing")?.submenu)
        #expect(sharing.items.map(\.title) == ["Invite Someone…", "Connect an Agent…"])
        menu.performActionForItem(at: 0)
        menu.performActionForItem(at: 1)
        sharing.performActionForItem(at: 0)
        #expect(actions == [.open(nil), .showInFinder, .open("people")])
    }
}
