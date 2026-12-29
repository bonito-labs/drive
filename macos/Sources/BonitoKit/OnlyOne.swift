import Foundation

public enum OnlyOne {
    /// False when another copy of the app already looks after this folder. The lock
    /// is held until the process ends, however it ends, and nothing it starts gets it.
    public static func claim(_ folder: URL) -> Bool {
        try? FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        let file = open(folder.appending(path: "app.lock").path, O_RDWR | O_CREAT | O_CLOEXEC, 0o600)
        // A folder that cannot be written is no reason not to start.
        guard file >= 0 else { return true }
        if flock(file, LOCK_EX | LOCK_NB) == 0 || errno != EWOULDBLOCK { return true }
        close(file)
        return false
    }
}
