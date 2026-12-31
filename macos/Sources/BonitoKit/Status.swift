import Foundation

/// What `bonito app` says about this computer. See internal/cli/console_app.go.
public struct AppStatus: Decodable, Sendable, Equatable {
    public struct Running: Decodable, Sendable, Equatable {
        public var url: String
        public var version: String
        public var shared: Bool
        /// What is wrong with the storage that several computers share.
        public var notice: String?

        public init(url: String, version: String = "1", shared: Bool = false, notice: String? = nil) {
            (self.url, self.version, self.shared, self.notice) = (url, version, shared, notice)
        }
    }

    public struct Server: Decodable, Sendable, Equatable {
        public var name: String
        public var url: String
        public var local: Bool
        public var code: String?
        public var error: String?
        public var drives: [Drive]

        public init(name: String, url: String, local: Bool = false, code: String? = nil, error: String? = nil, drives: [Drive] = []) {
            (self.name, self.url, self.local, self.code, self.error, self.drives) = (name, url, local, code, error, drives)
        }
    }

    public struct Drive: Decodable, Sendable, Equatable {
        public var id: String
        public var name: String
        public var holds: [Hold]?

        public init(id: String, name: String, holds: [Hold]? = nil) {
            (self.id, self.name, self.holds) = (id, name, holds)
        }
    }

    public struct Hold: Decodable, Sendable, Equatable {
        public struct Actor: Decodable, Sendable, Equatable {
            public var label: String?
        }
        public var id: String
        public var actor: Actor?
        public var files: Int
        public var reason: String?
        public var rule: String?

        public init(id: String, by label: String?, files: Int, reason: String? = nil) {
            (self.id, actor, self.files, self.reason) = (id, Actor(label: label), files, reason)
        }
    }

    public struct Mount: Decodable, Sendable, Equatable {
        public struct State: Decodable, Sendable, Equatable {
            public struct Problem: Decodable, Sendable, Equatable {
                public var path: String
                public var message: String
                public init(path: String, message: String) { (self.path, self.message) = (path, message) }
            }
            public struct Held: Decodable, Sendable, Equatable {
                public var id: String
                public var files: Int
            }
            public struct ReusedName: Decodable, Sendable, Equatable {
                public var path: String
                public var moved: String
                public var id: String?
                public var rev: Int?
                public var moved_id: String?
                public var moved_rev: Int?
            }
            public var state: String
            public var unsent_paths: [String]?
            public var problems: [Problem]?
            public var conflicts: [String]?
            public var held: [Held]?
            public var reused: [ReusedName]?

            public init(state: String = "connected", unsentPaths: [String]? = nil, problems: [Problem]? = nil, conflicts: [String]? = nil) {
                (self.state, unsent_paths, self.problems, self.conflicts) = (state, unsentPaths, problems, conflicts)
            }

            /// Only so many problems are named, and then nothing says how many more there are.
            static let most = 20
            var refusesAll: Bool { (problems?.count ?? 0) >= Self.most }
        }

        public var server: String
        public var drive: String
        public var drive_id: String
        public var folder: String
        public var on: Bool
        public var stopped: Bool?
        public var unsent: Int?
        public var status: State?

        public init(server: String, drive: String, id: String, folder: String, on: Bool = true, stopped: Bool = false, unsent: Int = 0, status: State? = nil) {
            (self.server, self.drive, drive_id, self.folder, self.on, self.stopped, self.unsent, self.status) = (server, drive, id, folder, on, stopped, unsent, status)
        }
    }

    public var version: String
    public var running: Running?
    public var `default`: String?
    public var servers: [Server]
    public var mounts: [Mount]
    public var mounts_unread: Bool?

    public init(version: String = "1", running: Running? = nil, default main: String? = nil, servers: [Server] = [], mounts: [Mount] = []) {
        (self.version, self.running, self.default, self.servers, self.mounts) = (version, running, main, servers, mounts)
    }

    /// The server answers and no longer has the drive of this folder, or not for this person.
    public func gone(_ mount: Mount) -> Bool {
        // A folder that is there knows it sooner than the list of drives, which is asked less often.
        if mount.on { return mount.status?.state == "closed" }
        guard let server = servers.first(where: { $0.name == mount.server }), server.error == nil else { return false }
        return !server.drives.contains { $0.id == mount.drive_id }
    }
}

/// A drive as the menu knows it, also while its server does not answer.
public struct DriveRef: Sendable, Equatable {
    public var server: String
    public var id: String
    public var name: String
    public var url: String
    public var folder: String?

    public var key: String { "\(server)/\(id)" }

    /// Every drive this computer knows, the default one first.
    public static func all(_ status: AppStatus) -> [DriveRef] {
        var out: [DriveRef] = []
        for server in status.servers {
            for drive in server.drives {
                let mount = status.mounts.first { $0.drive_id == drive.id }
                out.append(DriveRef(server: server.name, id: drive.id, name: drive.name, url: server.url, folder: mount.flatMap { $0.on ? $0.folder : nil }))
            }
        }
        for mount in status.mounts where !out.contains(where: { $0.id == mount.drive_id }) {
            guard let server = status.servers.first(where: { $0.name == mount.server }), server.error != nil else { continue }
            out.append(DriveRef(server: server.name, id: mount.drive_id, name: mount.drive, url: server.url, folder: mount.on ? mount.folder : nil))
        }
        let main = out.firstIndex { "\($0.server)/\($0.name)" == status.default || $0.key == status.default }
        if let main { out.insert(out.remove(at: main), at: 0) }
        return out
    }

    public static func titles(_ drives: [DriveRef]) -> [String] {
        drives.map { drive in
            let name = clip(drive.name)
            return drives.filter { $0.name == drive.name }.count > 1 ? "\(name) (\(clip(drive.server)))" : name
        }
    }
}

/// Text that came from a drive or a server, made safe to put in a menu.
public func clip(_ text: String, to limit: Int = 60) -> String {
    let kept = text.unicodeScalars.filter {
        switch $0.properties.generalCategory {
        case .control, .format, .lineSeparator, .paragraphSeparator: false
        default: true
        }
    }
    let clean = String(String.UnicodeScalarView(kept))
    return clean.count > limit ? clean.prefix(limit - 1) + "…" : clean
}
