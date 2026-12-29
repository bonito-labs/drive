import Foundation

/// Says what to do next so that the server runs and the drives are folders.
public struct Keeper: Sendable, Equatable {
    public enum Action: Sendable, Equatable {
        case up
        case mount(DriveRef)
        case unmount(folder: String)
        /// The running server is older than this app: unmount, stop, start.
        case update(folders: [String])

        var key: String {
            switch self {
            case .up: "up"
            case .mount(let drive): "mount \(drive.key)"
            case .unmount(let folder): "unmount \(folder)"
            case .update: "update"
            }
        }
    }

    public static let most = 8
    static let pauses: [TimeInterval] = [2, 5, 15, 60]
    /// How long the status may take to show what was done.
    static let settle: TimeInterval = 3

    private struct Failure: Sendable, Equatable {
        var count = 0
        var message = ""
    }

    public var busy = false
    public var quitting = false
    private var updated = false
    private var rest = Date.distantPast
    private var failures: [String: Failure] = [:]
    private var waits: [String: Date] = [:]

    public init() {}

    /// What to tell the person: things that failed twice in a row.
    public var troubles: [String] {
        Array(Set(failures.values.filter { $0.count > 1 }.map(\.message))).sorted()
    }

    /// The version a is newer than b. Anything but numbers is left alone.
    public static func newer(_ a: String, than b: String) -> Bool {
        func numbers(_ v: String) -> [Int]? {
            let parts = v.split(separator: ".", omittingEmptySubsequences: false).map { Int($0) }
            return parts.contains(nil) ? nil : parts.compactMap { $0 }
        }
        guard var x = numbers(a), var y = numbers(b) else { return false }
        x += Array(repeating: 0, count: max(0, y.count - x.count))
        y += Array(repeating: 0, count: max(0, x.count - y.count))
        return y.lexicographicallyPrecedes(x)
    }

    /// hasServer says that this Mac keeps the data of a server.
    public mutating func next(_ status: AppStatus, _ settings: Settings, hasServer: Bool, now: Date) -> Action? {
        // The folder of a drive that is gone goes too, unless something in it was not sent.
        let removals: [Action] = status.mounts.compactMap { mount in
            guard mount.on, (mount.unsent ?? 0) == 0, status.gone(mount) else { return nil }
            return .unmount(folder: mount.folder)
        }
        forget(status, settings, removals: removals)
        guard !busy, !quitting, now >= rest else { return nil }
        func ready(_ action: Action) -> Bool { waits[action.key].map { now >= $0 } ?? true }
        func pick(_ action: Action) -> Action {
            busy = true
            return action
        }
        if !updated, let running = status.running, Self.newer(status.version, than: running.version) {
            updated = true
            return pick(.update(folders: status.mounts.filter { $0.on || $0.stopped == true }.map(\.folder)))
        }
        if status.running == nil && hasServer && status.servers.contains(where: { $0.local && $0.error != nil }) && ready(.up) {
            return pick(.up)
        }
        let drives = DriveRef.all(status)
        for drive in drives where settings.hidden.contains(drive.key) {
            if let folder = drive.folder, ready(.unmount(folder: folder)) { return pick(.unmount(folder: folder)) }
        }
        for action in removals where ready(action) { return pick(action) }
        let on = status.mounts.filter(\.on)
        guard on.count < Self.most else { return nil }
        // A mount that ended by itself comes back, also while its server does not answer.
        for mount in status.mounts where mount.stopped == true && !mount.on && !status.gone(mount) {
            guard let server = status.servers.first(where: { $0.name == mount.server }) else { continue }
            let drive = DriveRef(server: server.name, id: mount.drive_id, name: mount.drive, url: server.url)
            if !settings.hidden.contains(drive.key) && ready(.mount(drive)) { return pick(.mount(drive)) }
        }
        for drive in drives where drive.folder == nil && !settings.hidden.contains(drive.key) {
            let reachable = status.servers.contains { $0.name == drive.server && $0.error == nil }
            let stopped = status.mounts.contains { $0.drive_id == drive.id && $0.stopped == true }
            if reachable && !stopped && !on.contains(where: { $0.drive_id == drive.id }) && ready(.mount(drive)) {
                return pick(.mount(drive))
            }
        }
        return nil
    }

    /// The person's own setup or join has ended. The status may not show its mount yet.
    public mutating func acted(now: Date) {
        busy = false
        rest = now + Self.settle
    }

    public mutating func finished(_ action: Action, failed message: String?, now: Date) {
        busy = false
        guard let message else {
            failures[action.key] = nil
            waits[action.key] = now + Self.settle
            return
        }
        var failure = failures[action.key] ?? Failure()
        failure.count += 1
        failure.message = message
        failures[action.key] = failure
        waits[action.key] = now + Self.pauses[min(failure.count, Self.pauses.count) - 1]
    }

    /// What has come right, or is no longer wanted, is no longer a failure.
    private mutating func forget(_ status: AppStatus, _ settings: Settings, removals: [Action]) {
        var open = Set(removals.map(\.key))
        if status.running == nil { open.insert("up") }
        for drive in DriveRef.all(status) {
            let wantsFolder = !settings.hidden.contains(drive.key)
            let hasFolder = drive.folder != nil
            let action = drive.folder.map { Action.unmount(folder: $0) } ?? .mount(drive)
            if wantsFolder != hasFolder {
                open.insert(action.key)
            } else if failures[action.key] != nil && !open.contains(action.key) {
                // Cancelling a Finder choice cancels its retry, unless the folder has to come out anyway.
                waits[action.key] = nil
            }
        }
        failures = failures.filter { open.contains($0.key) }
    }
}
