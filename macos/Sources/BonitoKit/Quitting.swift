import Foundation

public struct Question: Sendable, Equatable {
    public var title: String
    public var text: String?
    /// The first is the default.
    public var buttons: [String]

    public init(_ title: String, _ text: String? = nil, _ buttons: [String] = ["OK"]) {
        (self.title, self.text, self.buttons) = (title, text, buttons)
    }
}

/// What quitting needs from the app.
@MainActor public protocol Quitter: AnyObject {
    /// Returns the number of the button.
    func ask(_ question: Question) async -> Int
    /// Stops the Keeper, waits for what it is doing and returns the folders of ours and whether a server runs.
    func halt() async -> (folders: [String], server: Bool)
    func unmount(_ folder: String, force: Bool) async throws -> Int
    func down() async throws
    /// The program that keeps a folder busy, when it can be told.
    func blocker(_ folder: String) async -> String?
    func remember(quitStops: Bool)
}

public struct Quitting: Sendable {
    public var uploading = 0
    public var shared = false
    public var quitStops: Bool?
    /// A server no longer lets this Mac in, so what is left waits for that.
    public var signedOut = false
    /// Log out, restart or shut down: no questions.
    public var leaving = false

    public init() {}

    /// Returns false when the person wants to stay.
    @MainActor public func run(_ app: any Quitter) async -> Bool {
        if !leaving && uploading > 0 {
            let title = uploading == 1 ? "1 file is still uploading." : "\(uploading) files are still uploading."
            if await app.ask(Question(title, "If you quit now, what is left will not be in the drive.", ["Keep Uploading", "Quit Anyway"])) == 0 { return false }
        }
        if !leaving && shared {
            var stops = quitStops
            if stops == nil {
                let answer = await app.ask(Question("Other people use the drive on this Mac.", nil, ["Keep It Running", "Stop It Too", "Cancel"]))
                if answer == 2 { return false }
                stops = answer == 1
                app.remember(quitStops: answer == 1)
            }
            if stops == false { return true }
        }
        let (folders, server) = await app.halt()
        var left = 0
        for folder in folders {
            left += await unmount(folder, app)
        }
        if left > 0 && !leaving {
            let changes = left == 1 ? "1 change was not sent. It is safe on this Mac and goes" : "\(left) changes were not sent. They are safe on this Mac and go"
            let when = signedOut ? "after you sign in again" : "the next time you open Bonito Drive"
            _ = await app.ask(Question("\(changes) out \(when)."))
        }
        if server {
            do { try await app.down() } catch {
                if !leaving { _ = await app.ask(Question("The drive on this Mac did not stop.", error.localizedDescription)) }
            }
        }
        return true
    }

    @MainActor private func unmount(_ folder: String, _ app: any Quitter) async -> Int {
        while true {
            do { return try await app.unmount(folder, force: false) } catch {
                if leaving { return 0 }
                let message = error.localizedDescription
                if message.contains("is not mounted") { return 0 }
                var title = message
                if message.contains("still using the folder") {
                    let program = await app.blocker(folder).map { clip($0, to: 40) }
                    title = "\(program ?? "A program") still uses your drive"
                }
                if await app.ask(Question(title, "Close its files there, then try again.", ["Try Again", "Quit Anyway"])) == 1 {
                    do { return try await app.unmount(folder, force: true) } catch {
                        _ = await app.ask(Question("The folder may still be in Finder.", "Reopen Bonito Drive and check its status before moving or deleting files."))
                        return 0
                    }
                }
            }
        }
    }
}
