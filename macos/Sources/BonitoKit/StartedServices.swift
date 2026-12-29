/// Status can include services started outside the app or miss a service when settings break.
/// Only a successful launch supplies an instance that the CLI can verify at shutdown.
public struct StartedServices: Sendable {
    public struct Server: Sendable {
        public let instance: String
        public let data: String
    }

    public private(set) var server: Server?
    public private(set) var mounts: [String: String] = [:]

    public init() {}

    public mutating func record(_ result: UpResult) {
        if let id = result.server_instance, !id.isEmpty, let data = result.data, data.hasPrefix("/") {
            server = Server(instance: id, data: data)
        }
        record(folder: result.folder, instance: result.mount_instance)
    }

    public mutating func record(folder: String?, instance: String?) {
        if let folder, folder.hasPrefix("/"), let instance, !instance.isEmpty {
            mounts[folder] = instance
        }
    }

    public func canUpdate(_ folders: [String]) -> Bool {
        server != nil && folders.allSatisfy { mounts[$0] != nil }
    }

    public func updateAdvice(_ status: AppStatus) -> String? {
        guard let running = status.running, Keeper.newer(status.version, than: running.version),
              !canUpdate(status.mounts.filter { $0.on || $0.stopped == true }.map(\.folder)) else { return nil }
        return "An older Bonito is running. You can keep using it. To update, save your work and quit Bonito Drive. Stop the older drives and server where you started them, then reopen Bonito Drive."
    }

    public mutating func removed(_ folder: String) {
        mounts[folder] = nil
    }
}
