import Foundation

/// One line from `bonito app`.
public struct AppReply: Decodable, Sendable, Equatable {
    public struct Added: Decodable, Sendable, Equatable {
        public var files: Int
        public var skipped: Int?
        public var path: String?
        public var failed: Int?
        public var why: String?
    }
    public var id: Int?
    public var status: AppStatus?
    public var sent: Int?
    public var total: Int?
    public var added: Added?
    public var error: String?
}

/// Cuts a stream into lines and drops the ones that are too long to keep.
public struct LineSplitter {
    private var buffer = Data()
    private var dropping = false
    private let limit: Int

    public init(limit: Int = 4 << 20) { self.limit = limit }

    public mutating func add(_ data: Data) -> [Data] {
        var lines: [Data] = []
        var rest = data[...]
        while let end = rest.firstIndex(of: 0x0A) {
            if !dropping && buffer.count + rest[..<end].count <= limit {
                buffer.append(rest[..<end])
                lines.append(buffer)
            }
            buffer = Data()
            dropping = false
            rest = rest[(end + 1)...]
        }
        if !dropping { buffer.append(rest) }
        if buffer.count > limit {
            buffer = Data()
            dropping = true
        }
        return lines
    }
}

/// Keeps `bonito app` running for as long as the app does.
public final class Helper: @unchecked Sendable {
    public enum Event: Sendable {
        case reply(AppReply)
        case died
        /// Files for it came while no helper ran.
        case lost(Int)
    }

    private let binary: URL
    private let environment: [String: String]
    private let firstPause: TimeInterval
    private let onEvent: @Sendable (Event) -> Void
    private let queue = DispatchQueue(label: "helper")
    private let writing = DispatchQueue(label: "helper.input")
    private var process: Process?
    private var input: FileHandle?
    private var pause: TimeInterval
    private var stopped = false

    public init(binary: URL, environment: [String: String], pause: TimeInterval = 0.5, onEvent: @escaping @Sendable (Event) -> Void) {
        (self.binary, self.environment, firstPause, self.pause, self.onEvent) = (binary, environment, pause, pause, onEvent)
    }

    public static func pause(after last: TimeInterval) -> TimeInterval { min(last * 2, 30) }

    public func start() {
        queue.async { self.launch() }
    }

    public func refresh() {
        send(["refresh": true])
    }

    public func add(id: Int, drive: String, paths: [String]) {
        send(["id": id, "drive": drive, "add": paths]) { self.onEvent(.lost(id)) }
    }

    /// Ends the program that runs now; the next one starts after the pause.
    public func restart() {
        queue.async { self.end() }
    }

    /// Closes its input, which is how it is told to end.
    public func stop() {
        queue.async {
            self.stopped = true
            self.end()
        }
    }

    public var pid: Int32? { queue.sync { process?.processIdentifier } }

    private func end() {
        guard let process else { return }
        try? input?.close()
        input = nil
        queue.asyncAfter(deadline: .now() + 2) {
            if process.isRunning { kill(process.processIdentifier, SIGKILL) }
        }
    }

    private func send(_ line: [String: Any], lost: @escaping @Sendable () -> Void = {}) {
        guard let json = try? JSONSerialization.data(withJSONObject: line, options: [.sortedKeys]) else { return }
        let data = json + [0x0A]
        queue.async {
            guard let input = self.input else { return lost() }
            // A helper that does not read must not stop anything else.
            self.writing.async { try? input.write(contentsOf: data) }
        }
    }

    private func launch() {
        guard !stopped, process == nil else { return }
        let process = Process(), input = Pipe(), output = Pipe()
        process.executableURL = binary
        // With an explicit data folder, settings errors reach us on the JSON stream
        // even when the first read fails before any status is available.
        var arguments = ["app"]
        if let folder = Settings.folder(environment) {
            arguments.append("--data=" + folder.appending(path: "server", directoryHint: .isDirectory).path)
        }
        process.arguments = arguments
        process.environment = environment
        process.standardInput = input
        process.standardOutput = output
        process.standardError = FileHandle.nullDevice
        // Writing to a helper that has died must be an error, not the end of the app.
        _ = fcntl(input.fileHandleForWriting.fileDescriptor, F_SETNOSIGPIPE, 1)
        let began = Date()
        do { try process.run() } catch { return again(began) }
        self.process = process
        self.input = input.fileHandleForWriting
        let reading = output.fileHandleForReading
        Thread.detachNewThread { [weak self] in
            var lines = LineSplitter()
            var buffer = [UInt8](repeating: 0, count: 1 << 16)
            while true {
                // read gives what there is; FileHandle would wait for a full buffer.
                let count = read(reading.fileDescriptor, &buffer, buffer.count)
                if count < 0 && errno == EINTR { continue }
                if count <= 0 { break }
                for line in lines.add(Data(buffer[..<count])) {
                    if let reply = try? JSONDecoder().decode(AppReply.self, from: line) { self?.onEvent(.reply(reply)) }
                }
            }
            process.waitUntilExit()
            self?.queue.async { [weak self] in
                self?.process = nil
                self?.input = nil
                self?.again(began)
            }
        }
    }

    private func again(_ began: Date) {
        guard !stopped else { return }
        onEvent(.died)
        if Date().timeIntervalSince(began) > 30 { pause = firstPause }
        queue.asyncAfter(deadline: .now() + pause) { self.launch() }
        pause = Self.pause(after: pause)
    }
}
