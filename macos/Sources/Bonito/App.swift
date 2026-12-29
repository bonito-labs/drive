import AppKit
import BonitoKit
import ServiceManagement

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate, NSWindowDelegate, Quitter {
    let environment = ProcessInfo.processInfo.environment
    private(set) lazy var mode = TestMode(environment)
    private(set) lazy var engine = Engine.locate().map { Engine(binary: $0) }
    private lazy var folder = Settings.folder(environment)
    private var helper: Helper?
    private var notifier: (any Notifier)?
    let setup = SetupModel()
    private var setupWindow: NSWindow?
    private var console: ConsoleWindow?
    private var consoleDrive: DriveRef?

    private(set) var status: AppStatus?
    private(set) var settings = Settings()
    private(set) var shown = Shown(icon: .working, line: "Starting…", needs: [])
    private var keeper = Keeper()
    private var steady = Steady()
    private var telling = Telling()
    private var reviews = RenameReviews() {
        didSet {
            guard reviews != oldValue, let folder else { return }
            do { try reviews.save(folder) } catch { mode.log("reviews not saved: \(error.localizedDescription)") }
        }
    }
    private var settingUp = false
    /// The server is being started or brought up to date.
    private var starting = false
    private var openedOnLaunch = false

    private var nextAdd = 0
    private var adding: [Int: (count: Int, drive: DriveRef)] = [:]
    private(set) var added: (name: String, path: String, drive: DriveRef)?
    private var addedUntil = Date.distantPast
    var dropFeedback = DropFeedback()

    private var quitting = false
    private var answered = false
    private var leaving: Date?
    private var poweringOff = false
    weak var openMenu: NSMenu?

    func applicationDidFinishLaunching(_ notification: Notification) {
        if mode.quiet, let look = environment["BONITO_APP_LOOK"] { NSApp.appearance = NSAppearance(named: look == "dark" ? .darkAqua : .aqua) }
        settings = folder.map(Settings.load) ?? Settings()
        setup.start = { [weak self] name in self?.start(name) }
        setup.join = { [weak self] link, name in self?.join(link, as: name) }
        setup.showInFinder = { [weak self] in self?.showReady() }
        setup.chooseFolder = { [weak self] in self?.chooseFolder() }
        setup.openWindow = { [weak self] in self?.openReady() }
        setup.setLogin = { [weak self] on in self?.setLogin(on) }
        if isMisplaced() {
            setup.stage = .misplaced
            shown = Shown(icon: .attention, line: "Move Bonito Drive to Applications", needs: [])
            draw()
            showSetup()
            runScript()
            return
        }
        // Two would both run the server and the mounts, and quit under each other.
        if let folder, !OnlyOne.claim(folder) {
            mode.log("already running")
            exit(0)
        }
        reviews = folder.map(RenameReviews.load) ?? RenameReviews()
        draw()
        guard let engine else {
            shown = Shown(icon: .attention, line: EngineError.notFound.localizedDescription, needs: [])
            draw()
            _ = mode.ask(Question(shown.line))
            return
        }
        notifier = mode.quiet ? LogNotifier(log: mode.log) : CenterNotifier(
            open: { [weak self] in self?.follow($0) }, review: { [weak self] in self?.review($0) })
        NSWorkspace.shared.notificationCenter.addObserver(self, selector: #selector(powerOff), name: NSWorkspace.willPowerOffNotification, object: nil)
        helper = Helper(binary: engine.binary, environment: engine.environment) { [weak self] event in
            DispatchQueue.main.async { MainActor.assumeIsolated { self?.heard(event) } }
        }
        helper?.start()
        // In the common modes, so that the line moves while the menu is open.
        let timer = Timer(timeInterval: 0.25, repeats: true) { [weak self] _ in MainActor.assumeIsolated { self?.tick() } }
        RunLoop.main.add(timer, forMode: .common)
        runScript()
    }

    private func isMisplaced() -> Bool {
        let bundle = Bundle.main.bundleURL
        if bundle.path.contains("/AppTranslocation/") { return true }
        let readOnly = (try? bundle.resourceValues(forKeys: [.volumeIsReadOnlyKey]))?.volumeIsReadOnly == true
        return bundle.path.hasPrefix("/Volumes/") && readOnly
    }

    // MARK: Status

    private func heard(_ event: Helper.Event) {
        switch event {
        case .lost(let id):
            if adding.removeValue(forKey: id) != nil { fail("Bonito Drive was not ready. Drop the files again.") }
        case .died:
            if silent == nil { silent = Date() }
            if !adding.isEmpty { fail("The files were not all added. Drop them again.") }
            adding = [:]
        case .reply(let reply):
            if let new = reply.status { take(new) }
            if let id = reply.id, adding[id] != nil {
                answered(id, reply)
            } else if let error = reply.error {
                helperError = Engine.settingsMessage(error) ?? error
                mode.log("helper error")
                helper?.restart()
            }
        }
        render()
    }

    private func take(_ new: AppStatus) {
        status = new
        reviews.update(new, now: Date())
        silent = nil
        helperError = nil
        mode.log("status running=\(new.running != nil) mounts=\(new.mounts.map { "\($0.drive):\($0.on ? "on" : $0.stopped == true ? "stopped" : "off")" })")
        guard !openedOnLaunch, !quitting else { return }
        // Wait for the local service to start before opening a drive from a saved mount.
        if new.servers.isEmpty {
            showSetup()
        } else if new.servers.contains(where: { !$0.drives.isEmpty }) {
            if !mode.quiet && console == nil && setupWindow == nil { open(nil) }
        } else if new.servers.allSatisfy({ $0.error == nil }) {
            showSetup()
        } else {
            return
        }
        openedOnLaunch = true
    }

    private func tick() {
        if let status, !quitting {
            let hasServer = folder.map { FileManager.default.fileExists(atPath: $0.appending(path: "server").path) } ?? false
            if let action = keeper.next(status, settings, hasServer: hasServer, now: Date()) { perform(action) }
        }
        render()
        if let needs = telling.due(now: Date()) { notifier?.tell(needs) }
    }

    private func perform(_ action: Keeper.Action) {
        guard let engine else { return }
        mode.log("do \(action)")
        switch action {
        case .up, .update: starting = true
        default: break
        }
        Task {
            var failure: String?
            do {
                switch action {
                case .up:
                    let up = try await engine.up(listen: mode.listen)
                    made.record(up)
                case .mount(let drive):
                    let mount = try await engine.mount(drive.key)
                    made.record(folder: mount.folder, instance: mount.mount_instance)
                case .unmount(let folder):
                    _ = try await engine.unmount(folder, keep: false)
                    made.removed(folder)
                case .update(let folders):
                    guard made.canUpdate(folders), let server = made.server else { break }
                    for folder in folders {
                        _ = try await engine.unmount(folder, keep: true, instance: made.mounts[folder])
                        made.removed(folder)
                    }
                    try await engine.down(server)
                    let up = try await engine.up(listen: mode.listen)
                    made.record(up)
                }
            } catch {
                failure = error.localizedDescription
                mode.log("failed \(action): \(error.localizedDescription)")
            }
            starting = false
            keeper.finished(action, failed: failure, now: Date())
            helper?.refresh()
            render()
        }
    }

    private func render() {
        let now = Date()
        var doing = Activity()
        doing.quitting = quitting && keeper.quitting
        doing.starting = starting || settingUp
        doing.uploads = console?.uploads ?? 0
        doing.adding = adding.values.reduce(0) { $0 + $1.count }
        if now < addedUntil, let added { doing.added = "Added \(added.name)" }
        doing.dropError = dropFeedback.error
        doing.troubles = keeper.troubles
        if let status, let advice = made.updateAdvice(status) { doing.troubles.append(advice) }
        doing.hidden = settings.hidden
        if let helperError {
            doing.broken = helperError
        } else if let silent, now.timeIntervalSince(silent) > 10 {
            doing.broken = "Bonito Drive cannot tell whether your files are saved. Quit it and open it again."
        }
        let saving = steady.value(Unsent.of(status, hidden: settings.hidden), at: now)
        reviews.expire(now: now)
        let next = Shown.of(status, doing, saving: saving, reviews: reviews)
        telling.heard(next.needs, now: now)
        guard next != shown else { return }
        shown = next
        draw()
    }

    private func draw() {
        openMenu?.items.first?.title = shown.line
        mode.log("state icon=\(shown.icon) line=\(shown.line) needs=\(shown.needs.map(\.text))")
    }

    // MARK: Drives

    var drives: [DriveRef] { status.map(DriveRef.all) ?? [] }

    func takeOut(_ drive: DriveRef) {
        change { $0.hidden.insert(drive.key) }
    }

    func putIn(_ drive: DriveRef) {
        change { $0.hidden.remove(drive.key) }
    }

    private func change(_ edit: (inout Settings) -> Void) {
        edit(&settings)
        guard let folder else { return }
        do { try settings.save(folder) } catch { mode.log("settings not saved: \(error.localizedDescription)") }
    }

    func showInFinder(_ drive: DriveRef) {
        guard let folder = drive.folder else { return }
        mode.openOutside(URL(filePath: folder, directoryHint: .isDirectory))
    }

    // MARK: Window

    /// view is a page of the console, path what follows the drive in its address. No view shows the window as it was.
    func open(_ view: String?, path: String = "", on requested: DriveRef? = nil) {
        guard let engine, let drive = requested ?? consoleDrive ?? drives.first, let address = URL(string: drive.url) else { return }
        let page: String
        if console == nil {
            let window = ConsoleWindow(engine: engine, mode: mode)
            window.onClose = { [weak self] in self?.console = nil }
            window.onReviewed = { [weak self] server, address, review in
                self?.reviews.acknowledge(review, server: server, at: address)
                self?.render()
            }
            window.onUploads = { [weak self] count in
                self?.mode.log("uploads \(count)")
                self?.render()
            }
            console = window
            page = ConsoleWindow.route(view, path: path, drive: requested?.id)
        } else if view == nil && consoleDrive?.url == drive.url {
            page = ""
        } else {
            page = ConsoleWindow.route(view, path: path, drive: drive.id)
        }
        consoleDrive = drive
        console?.open(page, server: drive.server, at: address)
    }

    @objc func showSettings(_ sender: Any?) {
        if console != nil || !drives.isEmpty { open("settings") } else { showSetup() }
    }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        if !flag && !drives.isEmpty { open(nil) } else if !flag { showSetup() }
        return false
    }

    private func review(_ id: UUID) {
        guard let need = shown.needs.first(where: { $0.reviewID == id }) else { return }
        guard case .message(let detail) = need.page else { return followPage(need.page) }
        let question = Question("Review separate saves", detail, ["Keep for Later", "Keep both files"])
        guard mode.ask(question) == 1, shown.needs.contains(need) else { return }
        reviews.acknowledge(id)
        render()
    }

    func follow(_ need: Need) {
        if let id = need.reviewID { review(id) } else { followPage(need.page) }
    }

    private func followPage(_ page: Need.Page) {
        switch page {
        case .console(let view, let drive): open(view, on: drive)
        case .separate(let drive, let path): open("needs", path: path, on: drive)
        case .reveal(let folder): mode.openOutside(URL(filePath: folder, directoryHint: .isDirectory))
        case .signIn(let server, let own):
            if own { signInHere() } else { showSetup(signIn: server) }
        case .putIn(let drive): putIn(drive)
        case .message(let text): _ = mode.ask(Question(text))
        }
    }

    private func signInHere() {
        guard let engine else { return }
        mode.log("do sign-in")
        Task {
            do { try await engine.signInHere() } catch {
                _ = mode.ask(Question("Bonito could not sign in again.", error.localizedDescription))
            }
            helper?.refresh()
        }
    }

    // MARK: Setup

    func showSetup(signIn: String? = nil) {
        // A window left open on "… is ready" goes back to asking.
        if setup.stage != .misplaced && !settingUp && (setupWindow == nil || setup.stage != .ask || setup.signIn != signIn) {
            setup.ask(signIn: signIn)
        }
        mode.log("setup window \(setup.stage) \(setup.signIn ?? "")")
        if setupWindow == nil {
            setupWindow = setupPanel(SetupView(model: setup))
            setupWindow?.delegate = self
        }
        if let setupWindow { mode.present(setupWindow) }
    }

    func windowWillClose(_ notification: Notification) {
        if notification.object as? NSWindow === setupWindow { setupWindow = nil }
    }

    private func start(_ name: String) {
        act("Starting your drive…") { engine, listen in
            let up = try await engine.up(drive: name, listen: listen)
            self.made.record(up)
            return (up.server, up.drive, up.folder)
        }
    }

    private func join(_ link: String, as name: String?) {
        act("Joining…") { engine, _ in
            let joined = try await engine.join(link: link, name: name)
            self.made.record(folder: joined.folder, instance: joined.mount_instance)
            return (joined.server, joined.drive, joined.folder)
        }
    }

    private var made = StartedServices()
    var sharedServer: Bool { made.server != nil && status?.running?.shared == true }
    /// Since when the helper says nothing, and what it said last.
    private var silent: Date?
    private var helperError: String?
    private var ready: (server: String, drive: String?, folder: String?)?

    private func act(_ words: String, folder: String? = nil, _ work: @escaping @MainActor (Engine, String?) async throws -> (String, String?, String?)) {
        guard let engine, !settingUp, !quitting else { return }
        settingUp = true
        setup.progress = words
        setup.error = nil
        render()
        Task {
            // One thing at a time: whatever the Keeper does finishes first.
            while keeper.busy { try? await Task.sleep(for: .milliseconds(100)) }
            keeper.busy = true
            do {
                var done = try await work(engine, mode.listen)
                // `up` and `join` may leave the folder to us.
                if done.2 == nil, let drive = done.1,
                   let mount = await setup.putInFinder("\(done.0)/\(drive)", folder: folder, engine: engine) {
                    made.record(folder: mount.folder, instance: mount.mount_instance)
                    done.2 = mount.folder
                }
                setup.link = ""
                ready = done
                setup.openAtLogin = loginOn
                setup.stage = .ready(drive: done.1 ?? done.0, folder: done.2)
                mode.log("ready \(done.1 ?? done.0) \(done.2 ?? "")")
            } catch {
                setup.error = error.localizedDescription
                if error.localizedDescription.contains("already called") { setup.ownName = setup.ownName ?? "" }
                mode.log("setup error \(error.localizedDescription)")
            }
            keeper.acted(now: Date())
            settingUp = false
            setup.progress = nil
            helper?.refresh()
            render()
        }
    }

    private func chooseFolder() {
        guard let ready, ready.drive != nil, !settingUp, !quitting, !mode.quiet else { return }
        let panel = NSOpenPanel()
        panel.canChooseDirectories = true
        panel.canChooseFiles = false
        panel.canCreateDirectories = true
        panel.message = "Choose an empty folder or create a new one for your drive."
        guard panel.runModal() == .OK, let url = panel.url else { return }
        act("Putting it in Finder…", folder: url.path) { _, _ in ready }
    }

    private func showReady() {
        if setup.stage == .misplaced {
            if !mode.quiet { NSWorkspace.shared.activateFileViewerSelecting([Bundle.main.bundleURL]) }
        } else if let folder = ready?.folder {
            mode.openOutside(URL(filePath: folder, directoryHint: .isDirectory))
        }
    }

    private func openReady() {
        guard let ready else { return }
        guard let drive = drives.first(where: { $0.server == ready.server && (ready.drive == nil || $0.name == ready.drive) }) else {
            helper?.refresh()
            _ = mode.ask(Question("Bonito is still looking for this drive.", "Try opening it again in a moment."))
            return
        }
        setupWindow?.close()
        open("files", on: drive)
    }

    var loginOn: Bool { !mode.quiet && SMAppService.mainApp.status == .enabled }

    func setLogin(_ on: Bool) {
        if mode.quiet {
            mode.log("login item \(on)")
        } else {
            do {
                if on { try SMAppService.mainApp.register() } else { try SMAppService.mainApp.unregister() }
            } catch {
                _ = mode.ask(Question("Open at Login could not be changed.", error.localizedDescription))
            }
        }
        setup.openAtLogin = loginOn
    }

    // MARK: Dropped files

    private var canDrop: Bool { !quitting && setup.stage != .misplaced && !drives.isEmpty }

    func add(_ paths: [String]) {
        guard canDrop, let drive = drives.first else { return }
        nextAdd += 1
        adding[nextAdd] = (paths.count, drive)
        added = nil
        helper?.add(id: nextAdd, drive: drive.key, paths: paths)
        render()
    }

    private func answered(_ id: Int, _ reply: AppReply) {
        if let error = reply.error {
            fail("Could not add the files. \(error)")
        } else if let done = reply.added {
            let failed = done.failed ?? 0
            if failed > 0 {
                fail((done.files == 0 ? "Nothing was added. " : failed == 1 ? "1 file was not added. " : "\(failed) files were not added. ") + (done.why ?? ""))
            } else if done.files == 0 {
                fail("Nothing was added. These files cannot be kept in a drive.")
            }
            if done.files == 0 { adding[id] = nil; return }
            if let drive = adding[id]?.drive, let path = done.path {
                let name = done.files == 1 ? clip((path as NSString).lastPathComponent) : "\(done.files) files"
                added = (name, done.files == 1 ? path : "", drive)
                addedUntil = Date() + 5
            }
        } else {
            if let total = reply.total, total > 0 { adding[id]?.count = total }
            return
        }
        adding[id] = nil
    }

    private func fail(_ message: String) {
        mode.log("drop error \(message)")
        dropFeedback.error = message
    }

    func menuWasSeen() {
        guard dropFeedback.error != nil else { return }
        dropFeedback.menuClosed()
        render()
    }

    // MARK: Quitting

    @objc private func powerOff() { poweringOff = true }

    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        if engine == nil || setup.stage == .misplaced { return .terminateNow }
        if quitting { return .terminateLater }
        quitting = true
        // "why?": the system says that it is logging out, restarting or shutting down.
        let why = NSAppleEventManager.shared().currentAppleEvent?.attributeDescriptor(forKeyword: 0x7768_793F)
        var plan = Quitting()
        plan.leaving = poweringOff || why != nil
        plan.uploading = (console?.uploads ?? 0) + adding.values.reduce(0) { $0 + $1.count }
        plan.shared = sharedServer
        plan.signedOut = status.map { !Shown.signedOut($0).isEmpty } ?? false
        plan.quitStops = settings.quitStops
        answered = false
        if plan.leaving {
            leaving = Date() + 14.5
            let watchdog = Timer(timeInterval: 14.5, repeats: false) { [weak self] _ in MainActor.assumeIsolated { self?.answerQuit(true) } }
            RunLoop.main.add(watchdog, forMode: .common)
        }
        Task {
            let go = await plan.run(self)
            if !go {
                quitting = false
                render()
            }
            answerQuit(go)
        }
        return .terminateLater
    }

    private func answerQuit(_ go: Bool) {
        guard !answered else { return }
        answered = true
        mode.log("quit \(go)")
        NSApp.reply(toApplicationShouldTerminate: go)
    }

    func applicationWillTerminate(_ notification: Notification) {
        helper?.stop()
    }

    private func left(_ most: TimeInterval) -> TimeInterval {
        leaving.map { max(1, min(most, $0.timeIntervalSinceNow)) } ?? most
    }

    func ask(_ question: Question) async -> Int { mode.ask(question) }

    func halt() async -> (folders: [String], server: Bool) {
        keeper.quitting = true
        render()
        let patience = Date() + left(270)
        while (keeper.busy || settingUp) && Date() < patience { try? await Task.sleep(for: .milliseconds(100)) }
        helper?.stop()
        return (made.mounts.keys.sorted(), made.server != nil)
    }

    func unmount(_ folder: String, force: Bool) async throws -> Int {
        guard let instance = made.mounts[folder] else { return 0 }
        mode.log("unmount \(folder)\(force ? " --force" : "")")
        return try await engine?.unmount(folder, keep: true, force: force, instance: instance, timeout: left(70)) ?? 0
    }

    func down() async throws {
        guard let server = made.server else { return }
        mode.log("down")
        try await engine?.down(server, timeout: left(20))
    }

    /// Asked of lsof, in a process of its own: the app never touches the folder.
    func blocker(_ folder: String) async -> String? {
        let lsof = Engine(binary: URL(filePath: "/usr/sbin/lsof"), environment: [:])
        guard let out = try? await lsof.run(["-w", "-F", "c", "--", folder], timeout: 5) else { return nil }
        return String(decoding: out, as: UTF8.self).split(separator: "\n")
            .filter { $0.hasPrefix("c") }.map { String($0.dropFirst()) }
            .first { $0 != "bonito" }
    }

    func remember(quitStops: Bool) {
        change { $0.quitStops = quitStops }
    }

    /// Off means that quitting asks again.
    func keepRunning(_ on: Bool) {
        change { $0.quitStops = on ? false : nil }
    }

    // MARK: Test script

    private func runScript() {
        guard !mode.script.isEmpty else { return }
        Task {
            var scriptName: String?
            while status == nil && setup.stage != .misplaced { try? await Task.sleep(for: .milliseconds(100)) }
            for step in mode.script {
                if case .join = step { mode.log("step join") } else { mode.log("step \(step)") }
                switch step {
                case .setup(let name):
                    showSetup()
                    setup.name = name
                    setup.submitStart()
                    while settingUp { try? await Task.sleep(for: .milliseconds(100)) }
                case .add(let paths):
                    while drives.isEmpty { try? await Task.sleep(for: .milliseconds(100)) }
                    add(paths)
                case .open:
                    while drives.isEmpty { try? await Task.sleep(for: .milliseconds(100)) }
                    if case .ready = setup.stage, setupWindow != nil { openReady() } else { open(nil) }
                case .shot(let file):
                    if let console, console.window?.isVisible == true {
                        if let image = await console.picture() { mode.save(image, to: file) }
                    } else if let view = setupWindow?.contentView?.superview,
                              let image = view.bitmapImageRepForCachingDisplay(in: view.bounds) {
                        view.cacheDisplay(in: view.bounds, to: image)
                        mode.save(image, to: file)
                    }
                case .close: console?.window?.performClose(nil)
                case .wait(let file):
                    while !FileManager.default.fileExists(atPath: file) { try? await Task.sleep(for: .milliseconds(20)) }
                case .sleep(let seconds): try? await Task.sleep(for: .seconds(seconds))
                case .ownName(let name):
                    scriptName = name
                case .join(let link):
                    showSetup()
                    setup.link = link
                    if let scriptName { setup.ownName = scriptName }
                    setup.submitJoin()
                    while settingUp { try? await Task.sleep(for: .milliseconds(100)) }
                    if let error = setup.error { mode.log("setup says \(error)") }
                case .menu:
                    let menu = NSMenu()
                    menuNeedsUpdate(menu)
                    mode.log("menu \(menu.items.filter { !$0.isSeparatorItem }.map(\.title))")
                    menuDidClose(menu)
                case .click(let title):
                    let menu = NSMenu()
                    menuNeedsUpdate(menu)
                    defer { menuDidClose(menu) }
                    let application = NSApp.mainMenu?.items.first?.submenu?.items ?? []
                    let all = application + menu.items + menu.items.flatMap { $0.submenu?.items ?? [] }
                    if let item = all.first(where: { $0.title == title }), let owner = item.menu {
                        owner.performActionForItem(at: owner.index(of: item))
                    } else {
                        mode.log("no menu item \(title)")
                    }
                case .js(let file):
                    let result = await console?.evaluate((try? String(contentsOfFile: file, encoding: .utf8)) ?? "")
                    mode.log("js \(result ?? "no window")")
                case .logout:
                    poweringOff = true
                    fallthrough
                case .quit:
                    // From the run loop, as a click would: quitting waits for answers there.
                    NSApp.perform(#selector(NSApplication.terminate(_:)), with: nil, afterDelay: 0)
                }
            }
        }
    }
}
