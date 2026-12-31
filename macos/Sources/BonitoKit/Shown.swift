import Foundation

public enum Icon: String, Sendable {
    case normal, working, attention, offline
}

public struct Need: Sendable, Equatable {
    public enum Kind: Sendable { case hold, signedOut, refused, conflict, trouble, drop }

    public enum Page: Sendable, Equatable {
        /// A page of the window: files or needs of a drive.
        case console(String, DriveRef)
        /// Two files saved separately, shown side by side. path follows the drive under needs.
        case separate(DriveRef, path: String)
        case reveal(String)
        /// Access to a server has ended. own: this Mac keeps its data.
        case signIn(server: String, own: Bool)
        case putIn(DriveRef)
        case message(String)
    }

    public var kind: Kind
    public var text: String
    public var page: Page
    /// What it is about, so that each thing is told once.
    public var keys: [String]
    public internal(set) var reviewID: UUID?

    public init(_ kind: Kind, _ text: String, _ page: Page, keys: [String] = []) {
        (self.kind, self.text, self.page, self.keys) = (kind, text, page, keys)
    }
}

/// Changes on this Mac that the server does not have yet.
public struct Unsent: Sendable, Equatable {
    public var count: Int
    public var name: String?

    /// hidden: drives that were taken out of Finder. Nothing of theirs is on its way.
    public static func of(_ status: AppStatus?, hidden: Set<String> = []) -> Unsent? {
        guard let status else { return nil }
        var count = 0
        var names: [String] = []
        for mount in status.mounts where !status.gone(mount) && !mount.rests(hidden) && mount.status?.refusesAll != true {
            let refused = Set((mount.status?.problems ?? []).map(\.path))
            count += max(0, (mount.unsent ?? 0) - refused.count)
            names += (mount.status?.unsent_paths ?? []).filter { !refused.contains($0) }
        }
        return count > 0 ? Unsent(count: count, name: count == 1 ? names.first : nil) : nil
    }
}

extension AppStatus.Mount {
    func rests(_ hidden: Set<String>) -> Bool { !on && hidden.contains("\(server)/\(drive_id)") }
}

/// What the app is doing that the status does not say.
public struct Activity: Sendable, Equatable {
    /// Why the app no longer knows how things are.
    public var broken: String?
    public var hidden: Set<String> = []
    public var quitting = false
    public var starting = false
    public var uploads = 0
    public var adding = 0
    public var added: String?
    public var dropError: String?
    public var troubles: [String] = []

    public init() {}
}

/// The current save state, status line and actions in the Drive menu.
public struct Shown: Sendable, Equatable {
    public var icon: Icon
    public var line: String
    public var needs: [Need]
    /// What is wrong with the shared storage, in full. There is nothing to do about it in the app.
    public var notice: String?

    public init(icon: Icon, line: String, needs: [Need] = [], notice: String? = nil) {
        (self.icon, self.line, self.needs, self.notice) = (icon, line, needs, notice)
    }

    /// The first sentence of it, for the menu.
    public var noticeLine: String? {
        guard let notice, !notice.isEmpty else { return nil }
        let first = notice.range(of: ". ").map { String(notice[..<$0.lowerBound]) } ?? notice
        return clip(first, to: 90)
    }

    public static func of(_ status: AppStatus?, _ doing: Activity, saving: Unsent?, reviews: RenameReviews? = nil) -> Shown {
        let reused = reviews?.pending ?? status.map(RenameReviews.snapshot) ?? []
        var needs = status.map { needs($0, doing, reused: reused) } ?? []
        if let broken = doing.broken { needs.insert(Need(.trouble, clip(broken), .message(broken), keys: ["broken"]), at: 0) }
        let (line, icon) = line(status, doing, saving: saving, comparing: !reused.isEmpty)
        return Shown(icon: needs.isEmpty ? icon : .attention, line: line, needs: needs, notice: status?.running?.notice)
    }

    private static func line(_ status: AppStatus?, _ doing: Activity, saving: Unsent?, comparing: Bool) -> (String, Icon) {
        func count(_ n: Int, _ one: String, _ many: String) -> String { n == 1 ? "1 \(one)" : "\(n) \(many)" }
        if doing.quitting { return ("Saving before quitting…", .working) }
        if doing.starting { return ("Starting…", .working) }
        if doing.broken != nil { return ("Bonito Drive is not working", .offline) }
        guard let status else { return ("Starting…", .working) }
        if doing.adding > 0 { return ("Adding \(count(doing.adding, "file", "files"))", .working) }
        if doing.uploads > 0 { return ("Uploading \(count(doing.uploads, "file", "files"))", .working) }
        if doing.dropError == nil, let added = doing.added { return (added, .normal) }
        if status.servers.isEmpty { return ("Not set up yet", .normal) }
        // Nothing goes out while signed out, so it is neither "Saving" nor saved.
        let ended = signedOut(status)
        let kept = status.mounts.filter { ended.contains($0.server) }.reduce(0) { $0 + max(0, ($1.unsent ?? 0) - ($1.status?.problems?.count ?? 0)) }
        if kept > 0 { return ("Signed out. \(count(kept, "change waits", "changes wait")) on this Mac.", .offline) }
        let refused = status.mounts.contains { $0.status?.problems?.isEmpty == false }
        if !refused && !ended.isEmpty && ended.count == status.servers.count { return ("Signed out", .offline) }
        if status.running == nil && status.servers.contains(where: { $0.local && $0.error != nil && !ended.contains($0.name) }) { return ("Starting…", .working) }
        let cut = status.mounts.contains { $0.status?.state == "offline" }
        if cut || status.servers.allSatisfy({ $0.code == "unavailable" }) {
            let waiting = status.mounts.reduce(0) { $0 + ($1.unsent ?? 0) }
            if waiting == 0 { return ("Offline", .offline) }
            return ("Offline. \(count(waiting, "change waits", "changes wait")) on this Mac.", .offline)
        }
        // A count from the last successful read cannot confirm progress.
        if status.mounts_unread == true && doing.dropError == nil && !refused {
            return ("Can’t check if everything is saved", .attention)
        }
        if let saving {
            if let name = saving.name { return ("Saving \(clip((name as NSString).lastPathComponent))", .working) }
            return ("Saving \(count(saving.count, "file", "files"))", .working)
        }
        if doing.dropError != nil { return ("Not all files were added", .attention) }
        let left = status.mounts.contains { ($0.unsent ?? 0) > 0 && (status.gone($0) || $0.rests(doing.hidden)) }
        if refused || left { return ("Not everything is saved", .normal) }
        if comparing {
            return ("Saved separately. Compare files.", .attention)
        }
        return ("Everything is saved", .normal)
    }

    /// The servers that no longer let this Mac in.
    public static func signedOut(_ status: AppStatus) -> [String] {
        status.servers.filter { server in
            server.code == "unauthorized" || status.mounts.contains { $0.server == server.name && $0.status?.state == "signed_out" }
        }.map(\.name)
    }

    /// More refused files than this are one line of the menu.
    private static let named = 5

    private static func needs(_ status: AppStatus, _ doing: Activity, reused: [Need]) -> [Need] {
        let drives = DriveRef.all(status)
        func files(_ n: Int) -> String { n == 1 ? "1 file" : "\(n) files" }
        var holds: [Need] = [], signedOut: [Need] = [], refused: [Need] = [], conflicts: [Need] = []
        var seen: Set<String> = []
        for server in status.servers {
            for drive in server.drives {
                guard let ref = drives.first(where: { $0.id == drive.id }) else { continue }
                for hold in drive.holds ?? [] where seen.insert(hold.id).inserted {
                    let who = clip(hold.actor?.label ?? "Someone", to: 40)
                    let text = hold.reason == "rule" ? "\(who)'s change waits for you" : "\(who) wants to delete \(files(hold.files))"
                    holds.append(Need(.hold, text, .console("needs", ref), keys: ["hold \(hold.id)"]))
                }
            }
        }
        var rest: [Need] = []
        for mount in status.mounts {
            let unsent = mount.unsent ?? 0
            let changes = unsent == 1 ? "1 change" : "\(unsent) changes"
            if status.gone(mount) {
                let kept = unsent == 0 ? "" : " \(changes) that did not reach it \(unsent == 1 ? "is" : "are") kept on this Mac and \(unsent == 1 ? "goes" : "go") out if the drive comes back."
                rest.append(Need(.trouble, "\(clip(mount.drive, to: 40)) is not there any more" + (unsent == 0 ? "" : ", \(changes) \(unsent == 1 ? "waits" : "wait")"),
                                 .message("\(clip(mount.drive)) was deleted, or you may no longer open it.\(kept)"), keys: ["gone \(mount.server)/\(mount.drive_id)"]))
                continue
            }
            guard let ref = drives.first(where: { $0.id == mount.drive_id }) else { continue }
            if mount.rests(doing.hidden) && unsent > 0 {
                rest.append(Need(.trouble, "Put \(clip(ref.name, to: 40)) back in Finder to save \(changes)", .putIn(ref), keys: ["left \(ref.key)"]))
            }
            guard let state = mount.status else { continue }
            for hold in state.held ?? [] where seen.insert(hold.id).inserted {
                holds.append(Need(.hold, "A delete of \(files(hold.files)) waits for you", .console("needs", ref), keys: ["hold \(hold.id)"]))
            }
            let problems = (state.problems ?? []).sorted { $0.path < $1.path }
            if problems.count > Self.named {
                let many = state.refusesAll ? "Many" : "\(problems.count)"
                refused.append(Need(.refused, "\(many) files cannot be saved: \(clip(problems[0].message))", .reveal(mount.folder), keys: ["refused \(ref.key)"]))
            }
            for problem in problems.count > Self.named ? [] : problems {
                let name = clip((problem.path as NSString).lastPathComponent)
                refused.append(Need(.refused, "\(name) cannot be saved: \(clip(problem.message))", .reveal(mount.folder), keys: ["refused \(ref.key) \(problem.path)"]))
            }
            let copies = state.conflicts ?? []
            if !copies.isEmpty {
                let text = copies.count == 1 ? "\(clip(original(copies[0]))) has a second version" : "\(copies.count) files have a second version"
                conflicts.append(Need(.conflict, text, .console("needs", ref), keys: copies.map { "conflict \(ref.key) \($0)" }))
            }
        }
        let ended = Self.signedOut(status)
        for server in status.servers where ended.contains(server.name) {
            let page = Need.Page.signIn(server: server.name, own: server.url == status.running?.url)
            // This Mac's own server has no name a person gave it.
            let what = server.url == status.running?.url ? "your drive" : clip(server.name, to: 40)
            signedOut.append(Need(.signedOut, "Sign in to \(what) again", page, keys: ["signed out \(server.name)"]))
        }
        rest += doing.troubles.map { Need(.trouble, clip($0), .message($0)) }
        if let error = doing.dropError { rest.append(Need(.drop, clip(error), .message(error))) }
        return holds + signedOut + refused + conflicts + reused + rest
    }

    /// The name a conflict copy was made from.
    static func original(_ path: String) -> String {
        let name = (path as NSString).lastPathComponent
        return name.replacingOccurrences(of: #" \(conflict [^)]*\)"#, with: "", options: .regularExpression)
    }
}

/// Keeps "Saving" from flickering: it shows after 300 ms and then stays for a second.
public struct Steady: Sendable {
    private var began: Date?
    private var shown: Date?
    private var last: Unsent?

    public init() {}

    public mutating func value(_ now: Unsent?, at time: Date) -> Unsent? {
        if let now {
            began = began ?? time
            if shown == nil && time.timeIntervalSince(began!) >= 0.3 { shown = time }
            last = now
            return shown == nil ? nil : now
        }
        began = nil
        if let shown, time.timeIntervalSince(shown) < 1 { return last }
        shown = nil
        return nil
    }
}
