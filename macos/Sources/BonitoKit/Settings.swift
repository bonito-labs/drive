import Foundation

/// app.json in the Bonito folder.
public struct Settings: Codable, Sendable, Equatable {
    /// Drives (server/id) the person took out of Finder.
    public var hidden: Set<String> = []
    /// What to do when others use the drive on this Mac. Nil until asked.
    public var quitStops: Bool?

    public init() {}

    public init(from decoder: any Decoder) throws {
        let values = try decoder.container(keyedBy: CodingKeys.self)
        hidden = try values.decodeIfPresent(Set<String>.self, forKey: .hidden) ?? []
        quitStops = try values.decodeIfPresent(Bool.self, forKey: .quitStops)
    }

    /// The folder the binary keeps its config in. See internal/config.
    public static func folder(_ environment: [String: String]) -> URL? {
        if let own = environment["BONITO_HOME"], !own.isEmpty { return URL(filePath: own, directoryHint: .isDirectory) }
        guard let home = environment["HOME"], !home.isEmpty else { return nil }
        return URL(filePath: home, directoryHint: .isDirectory).appending(path: "Library/Application Support/bonito", directoryHint: .isDirectory)
    }

    public static func load(_ folder: URL) -> Settings {
        guard let data = try? Data(contentsOf: folder.appending(path: "app.json")),
              let settings = try? JSONDecoder().decode(Settings.self, from: data) else { return Settings() }
        return settings
    }

    public func save(_ folder: URL) throws {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .prettyPrinted]
        try Self.write(try encoder.encode(self), to: "app.json", in: folder)
    }

    static func write(_ data: Data, to name: String, in folder: URL) throws {
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        let file = folder.appending(path: name), temporary = folder.appending(path: "\(name).\(UUID().uuidString)")
        guard FileManager.default.createFile(atPath: temporary.path, contents: data, attributes: [.posixPermissions: 0o600]) else {
            throw CocoaError(.fileWriteUnknown)
        }
        if rename(temporary.path, file.path) != 0 {
            try? FileManager.default.removeItem(at: temporary)
            throw CocoaError(.fileWriteUnknown)
        }
    }
}
