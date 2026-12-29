import Foundation

/// Keep separate saves in the menu for up to a day after the last report,
/// even if the mount stops or the app reopens before the person sees them.
public struct RenameReviews: Sendable, Equatable {
    private struct Entry: Sendable, Equatable, Codable {
        var server: String
        var url: String
        var drive: String
        var name: String
        var folder: String
        var path: String
        var moved: String
        var id: String?
        var movedID: String?
        var rev: Int?
        var movedRev: Int?
        var review: UUID
        var seen: Date
        var reported = true
        var reviewed = false

        /// File IDs outlast further renames. Without them only the exact bytes of both paths count.
        func same(_ other: Entry) -> Bool {
            if let id, let movedID, let theirID = other.id, let theirMovedID = other.movedID {
                return id.utf8.elementsEqual(theirID.utf8) && movedID.utf8.elementsEqual(theirMovedID.utf8)
            }
            return path.utf8.elementsEqual(other.path.utf8) && moved.utf8.elementsEqual(other.moved.utf8)
        }

        /// A second mount can lag on either file. Never accept an older answer
        /// just because that mount reported first or the other one went away.
        mutating func keepNewerRevisions(from other: Entry) {
            guard let id, let movedID, other.id == id && other.movedID == movedID else { return }
            if let otherRev = other.rev, otherRev > (rev ?? 0) { (rev, path) = (otherRev, other.path) }
            if let otherRev = other.movedRev, otherRev > (movedRev ?? 0) { (movedRev, moved) = (otherRev, other.moved) }
        }
    }

    private static let file = "reviews.json"
    private static let most = 100
    private var entries: [Entry] = []

    var pending: [Need] {
        let active = entries.filter { !$0.reviewed }
        let needs = active.map { Self.need($0, review: $0.review) }
        let groups = Dictionary(grouping: needs, by: \.text)
        return needs.indices.map { index in
            var need = needs[index]
            if groups[need.text, default: []].count > 1 {
                need.text += " (\(clip(active[index].name, to: 30)), #\(index + 1))"
            }
            return need
        }
    }

    public init() {}

    /// A missing or unreadable file means there is nothing to review.
    public static func load(_ folder: URL) -> RenameReviews {
        var reviews = RenameReviews()
        if let data = try? Data(contentsOf: folder.appending(path: file)),
           let entries = try? JSONDecoder().decode([Entry].self, from: data) {
            reviews.entries = Array(entries.prefix(most))
        }
        return reviews
    }

    public func save(_ folder: URL) throws {
        if entries.isEmpty {
            let saved = folder.appending(path: Self.file)
            if unlink(saved.path) != 0 && errno != ENOENT { throw CocoaError(.fileWriteUnknown) }
            return
        }
        try Settings.write(try JSONEncoder().encode(entries), to: Self.file, in: folder)
    }

    public mutating func acknowledge(_ review: UUID) {
        drop { $0.review == review }
    }

    /// A page may be ahead of the mount. It cannot dismiss a revision newer than the ones it checked.
    public mutating func acknowledge(_ answer: PageMessage.Review, server: String, at address: URL) {
        drop {
            $0.server == server && $0.url == address.absoluteString && $0.drive == answer.drive
                && $0.movedID == answer.movedID && $0.id == answer.id
                && ($0.movedRev ?? 0) <= answer.movedRev && ($0.rev ?? 0) <= answer.rev
        }
    }

    /// A pair the mount still reports is remembered as reviewed, so that it stays quiet.
    private mutating func drop(_ which: (Entry) -> Bool) {
        for index in entries.indices.reversed() where which(entries[index]) {
            if entries[index].reported { entries[index].reviewed = true }
            else { entries.remove(at: index) }
        }
    }

    public mutating func expire(now: Date) {
        entries.removeAll { now.timeIntervalSince($0.seen) >= 24 * 60 * 60 }
    }

    public mutating func update(_ status: AppStatus, now: Date) {
        expire(now: now)
        let signedOut = Shown.signedOut(status)
        entries.removeAll { entry in
            guard !signedOut.contains(entry.server),
                  let server = status.servers.first(where: { $0.name == entry.server && $0.url == entry.url }) else { return true }
            let mounts = status.mounts.filter { $0.server == entry.server && $0.drive_id == entry.drive }
            if mounts.contains(where: status.gone) { return true }
            // Even if the mount record is gone, an authoritative server list can revoke access.
            return mounts.isEmpty && server.error == nil && !server.drives.contains { $0.id == entry.drive }
        }
        let live = status.mounts.filter { $0.on && !status.gone($0) && !signedOut.contains($0.server) }
        let limit = AppStatus.Mount.State.most
        var next: [Entry] = []
        var read: Set<[String]> = []
        for first in live where read.insert([first.server, first.drive_id]).inserted {
            let mounts = live.filter { $0.server == first.server && $0.drive_id == first.drive_id }
            let previous = entries.filter { $0.server == first.server && $0.drive == first.drive_id }
            guard let url = status.servers.first(where: { $0.name == first.server })?.url else { continue }
            var current: [Entry] = []
            for mount in mounts {
                for report in Self.reports(mount).prefix(limit) {
                    var entry = Self.entry(mount, report, url: url, now: now)
                    if let index = current.firstIndex(where: { $0.same(entry) }) {
                        current[index].keepNewerRevisions(from: entry)
                        continue
                    }
                    guard current.count < limit else { continue }
                    if let known = previous.first(where: { $0.same(entry) }) {
                        entry.keepNewerRevisions(from: known)
                        // After a gap an old alert must not dismiss this occurrence.
                        if known.reported {
                            (entry.review, entry.reviewed) = (known.review, known.reviewed)
                            if now.timeIntervalSince(known.seen) < 60 { entry.seen = known.seen }
                        }
                    }
                    current.append(entry)
                }
            }
            // A complete read without this pair re-arms an acknowledged notice.
            // Missing status or a full list cannot establish that absence.
            let complete = status.mounts_unread != true && mounts.allSatisfy {
                $0.status?.state == "connected" && ($0.status?.reused?.count ?? 0) < limit
            }
            for var entry in previous where !current.contains(where: { $0.same(entry) }) {
                if current.count == limit { break }
                if complete {
                    if entry.reviewed { continue }
                    entry.reported = false
                }
                current.append(entry)
            }
            next += current
        }
        // A drive that is not in Finder now, as right after the app opens, keeps what it had.
        next += entries.filter { !read.contains([$0.server, $0.drive]) }
        entries = Array(next.prefix(Self.most))
    }

    static func snapshot(_ status: AppStatus) -> [Need] {
        var snapshot = RenameReviews()
        snapshot.update(status, now: .distantPast)
        return snapshot.entries.map { need($0, review: nil) }
    }

    /// A conflict copy has its own line in the menu and gets no second one.
    private static func reports(_ mount: AppStatus.Mount) -> [AppStatus.Mount.State.ReusedName] {
        let copies = Set((mount.status?.conflicts ?? []).map { Data($0.utf8) })
        return (mount.status?.reused ?? []).filter { !copies.contains(Data($0.path.utf8)) && !copies.contains(Data($0.moved.utf8)) }
    }

    private static func entry(_ mount: AppStatus.Mount, _ pair: AppStatus.Mount.State.ReusedName, url: String, now: Date) -> Entry {
        // An ID goes into an address, so one that could change the route counts as missing.
        func safe(_ id: String?) -> String? {
            guard let id, (1...128).contains(id.utf8.count),
                  id.allSatisfy({ $0.isASCII && ($0.isLetter || $0.isNumber || $0 == "_" || $0 == "-") }) else { return nil }
            return id
        }
        return Entry(server: mount.server, url: url, drive: mount.drive_id, name: mount.drive, folder: mount.folder,
                     path: pair.path, moved: pair.moved, id: safe(pair.id), movedID: safe(pair.moved_id),
                     rev: pair.rev, movedRev: pair.moved_rev, review: UUID(), seen: now)
    }

    /// The end of a long path, which is where two files of one name differ.
    private static func tail(_ path: String) -> String {
        let clean = clip(path, to: .max)
        return clean.count > 40 ? "…\(clean.suffix(39))" : clean
    }

    private static func need(_ entry: Entry, review: UUID?) -> Need {
        var old = (entry.path as NSString).lastPathComponent, new = (entry.moved as NSString).lastPathComponent
        if old == new { (old, new) = (tail(entry.path), tail(entry.moved)) }
        let page: Need.Page
        if let id = entry.id, let movedID = entry.movedID, id != movedID {
            let drive = DriveRef(server: entry.server, id: entry.drive, name: entry.name, url: entry.url, folder: entry.folder)
            page = .separate(drive, path: "separate/\(movedID)/\(id)")
        } else {
            page = .message("""
            These files in \(clip(entry.name)) (\(clip(entry.server))) may contain overlapping edits.

            Bonito saw these locations at the time of the save. The files may have moved or changed since then.

            Folder
            \(clip(entry.folder, to: .max))

            Separate file at the old name
            \(clip(entry.path, to: .max))

            Moved file
            \(clip(entry.moved, to: .max))

            If both files are still available, compare them. If you meant to edit the moved file, copy the changes you want into it. If you meant to create a separate file, keep both as they are.
            """)
        }
        let key = review?.uuidString ?? [entry.server, entry.drive, entry.folder, entry.path, entry.moved].joined(separator: "\0")
        var need = Need(.conflict, "\(clip(old, to: 40)) and \(clip(new, to: 40)) were saved separately", page, keys: ["reused \(key)"])
        need.reviewID = review
        return need
    }
}
