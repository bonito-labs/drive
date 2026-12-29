import Foundation

public enum EngineError: LocalizedError, Equatable {
    case notFound, timedOut, tooMuch, badAnswer
    case failed(String)

    public var errorDescription: String? {
        switch self {
        case .notFound: "The bonito program is missing from this app. Install the app again."
        case .timedOut: "Bonito took too long to answer. Try again."
        case .tooMuch: "Bonito answered with more than the app can read."
        case .badAnswer: "Bonito answered in a way the app does not understand. Update the app."
        case .failed(let message): message
        }
    }
}

public struct UpResult: Decodable, Sendable, Equatable {
    public var server_instance: String?
    public var data: String?
    public var url: String
    public var server: String
    public var drive: String
    public var mount_instance: String?
    public var folder: String?
}

public struct JoinResult: Decodable, Sendable, Equatable {
    public var server: String
    public var drive: String?
    public var mount_instance: String?
    public var folder: String?
}

/// What `mount --json` says.
public struct MountResult: Decodable, Sendable, Equatable {
    public var mount_instance: String?
    public var folder: String
}

/// Runs the bonito binary, which does all the real work.
public struct Engine: Sendable {
    public var binary: URL
    public var environment: [String: String]
    public var limit = 4 << 20

    public init(binary: URL, environment: [String: String] = ProcessInfo.processInfo.environment) {
        self.binary = binary
        self.environment = environment
    }

    public static func locate(bundle: Bundle = .main, environment: [String: String] = ProcessInfo.processInfo.environment) -> URL? {
        #if DEBUG
        if let path = environment["BONITO_BIN"], !path.isEmpty { return URL(filePath: path) }
        #endif
        let url = bundle.bundleURL.appending(path: "Contents/Helpers/bonito")
        return FileManager.default.isExecutableFile(atPath: url.path) ? url : nil
    }

    public func up(drive: String? = nil, listen: String? = nil, timeout: TimeInterval = 120) async throws -> UpResult {
        try await decode(["up", "--json"] + (drive.map { ["--drive=\($0)"] } ?? []) + (listen.map { ["--listen=\($0)"] } ?? []), timeout: timeout)
    }

    /// The first listing of a large drive takes a while.
    public func mount(_ drive: String, folder: String? = nil, timeout: TimeInterval = 100) async throws -> MountResult {
        try await decode(["mount", "--json", "--", drive] + (folder.map { [$0] } ?? []), timeout: timeout)
    }

    /// Returns how many changes could not be sent and stay on this computer.
    /// keep: it comes back at the next login. Without it the person has put the drive away.
    public func unmount(_ folder: String, keep: Bool, force: Bool = false, instance: String? = nil, timeout: TimeInterval = 70) async throws -> Int {
        var arguments = ["unmount"]
        if keep { arguments.append("--keep") }
        if force { arguments.append("--force") }
        if let instance { arguments.append("--if-instance=\(instance)") }
        let out = try await run(arguments + ["--", folder], timeout: timeout)
        return Self.unsent(String(decoding: out, as: UTF8.self))
    }

    public func down(_ server: StartedServices.Server, timeout: TimeInterval = 20) async throws {
        try await run(["down", "--if-instance=\(server.instance)", "--data=\(server.data)"], timeout: timeout)
    }

    /// Signs this Mac in to its own server again.
    public func signInHere(timeout: TimeInterval = 30) async throws {
        try await run(["admin", "sign-in"], timeout: timeout)
    }

    public func join(link: String, name: String? = nil) async throws -> JoinResult {
        try await decode(["join", "--json"] + (name.map { ["--name=\($0)"] } ?? []) + ["--", link], timeout: 150)
    }

    static func unsent(_ output: String) -> Int {
        output.split(whereSeparator: \.isNewline).reduce(0) { sum, line in
            guard line.hasPrefix("Not sent yet: ") else { return sum }
            return sum + (Int(line.dropFirst("Not sent yet: ".count).prefix { $0.isNumber }) ?? 0)
        }
    }

    public func consoleLink(server: String?, at address: URL) async throws -> ConsoleLink {
        let data = try await run(["open", "--print"] + (server.map { ["--server=\($0)"] } ?? []), timeout: 15)
        guard let link = ConsoleLink(printed: String(decoding: data, as: UTF8.self), server: address) else {
            throw EngineError.badAnswer
        }
        return link
    }

    private func decode<T: Decodable>(_ arguments: [String], timeout: TimeInterval) async throws -> T {
        let data = try await run(arguments, timeout: timeout)
        guard let value = try? JSONDecoder().decode(T.self, from: data) else { throw EngineError.badAnswer }
        return value
    }

    @discardableResult
    public func run(_ arguments: [String], timeout: TimeInterval) async throws -> Data {
        let cancelled = Flag()
        return try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { continuation in
                DispatchQueue.global().async {
                    continuation.resume(with: Result { try runNow(arguments, timeout: timeout, cancelled: cancelled) })
                }
            }
        } onCancel: {
            cancelled.set()
        }
    }

    /// Blocks its thread. One loop reads both pipes, so neither can fill and stall the child.
    private func runNow(_ arguments: [String], timeout: TimeInterval, cancelled: Flag) throws -> Data {
        if cancelled.isSet { throw CancellationError() }
        let process = Process(), out = Pipe(), err = Pipe()
        process.executableURL = binary
        process.arguments = arguments
        process.environment = environment
        process.standardInput = FileHandle.nullDevice
        process.standardOutput = out
        process.standardError = err
        do { try process.run() } catch { throw EngineError.notFound }

        var fds = [out, err].map { pollfd(fd: $0.fileHandleForReading.fileDescriptor, events: Int16(POLLIN), revents: 0) }
        var output = [Data(), Data()]
        var buffer = [UInt8](repeating: 0, count: 1 << 16)
        let deadline = Date(timeIntervalSinceNow: timeout)
        var failure: (any Error)?
        var stopped: Date?, exited: Date?
        while true {
            poll(&fds, 2, 20)
            for i in 0..<2 where fds[i].fd >= 0 && fds[i].revents != 0 {
                let count = read(fds[i].fd, &buffer, buffer.count)
                if count <= 0 { fds[i].fd = -1; continue }
                output[i].append(contentsOf: buffer[..<count])
            }
            if output[1].count > 1 << 16 { output[1] = Data(output[1].suffix(1 << 14)) }
            if process.isRunning {
                if failure == nil {
                    if cancelled.isSet { failure = CancellationError() }
                    else if output[0].count > limit { failure = EngineError.tooMuch }
                    else if Date() > deadline { failure = EngineError.timedOut }
                    if failure != nil { process.terminate(); stopped = Date() }
                } else if let stopped, Date().timeIntervalSince(stopped) > 1 {
                    kill(process.processIdentifier, SIGKILL)
                }
            } else {
                exited = exited ?? Date()
                // Something the child started may keep a pipe open for ever.
                if fds.allSatisfy({ $0.fd < 0 }) || Date().timeIntervalSince(exited!) > 0.5 { break }
            }
        }
        if let failure { throw failure }
        if output[0].count > limit { throw EngineError.tooMuch }
        if process.terminationStatus != 0 {
            throw EngineError.failed(Self.message(stderr: output[1], status: process.terminationStatus))
        }
        return output[0]
    }

    /// The binary's last line is written for people, after the name of the command.
    static func message(stderr: Data, status: Int32) -> String {
        let output = String(decoding: stderr, as: UTF8.self)
        let last = output.split(whereSeparator: \.isNewline)
            .last { !$0.allSatisfy(\.isWhitespace) }
        guard var line = last.map({ $0.trimmingCharacters(in: .whitespaces) }) else {
            return "Bonito stopped with status \(status) and gave no reason."
        }
        if let prefix = line.range(of: #"^bonito [a-z ]+: "#, options: .regularExpression) {
            line.removeSubrange(prefix)
        }
        if line.hasPrefix("The server stopped while starting.") || line.hasPrefix("The server did not answer in time") {
            // The preceding lines are from server.log and may contain private data.
            let detail = output.lowercased()
            if detail.contains("address already in use") {
                return "Another app is using Bonito’s port. Close that app and try again."
            }
            if detail.contains("no space left") || detail.contains("disk is full") {
                return "Bonito could not start. Free some disk space and try again."
            }
            if detail.contains("permission denied") || detail.contains("operation not permitted") {
                return "Bonito could not start. Check your permissions for the Bonito data folder and try again."
            }
            let reason = line.hasPrefix("The server did not answer") ? "Bonito took too much time to start." : "Bonito could not start."
            return reason + " Try again. If it happens again, check server.log in Bonito’s data folder."
        }
        return settingsMessage(line) ?? String(line.prefix(400))
    }

    public static func settingsMessage(_ line: String) -> String? {
        guard line.contains("config.json is damaged.") else { return nil }
        return "Bonito’s settings are damaged. Restore config.json from a backup and reopen Bonito Drive."
    }
}

private final class Flag: @unchecked Sendable {
    private let lock = NSLock()
    private var value = false
    var isSet: Bool { lock.withLock { value } }
    func set() { lock.withLock { value = true } }
}
