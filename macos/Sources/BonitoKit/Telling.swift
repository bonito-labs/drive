import Foundation

/// How the app reaches a person who is not looking at the menu.
@MainActor public protocol Notifier {
    func tell(_ needs: [Need])
}

/// Picks what is new enough to tell, and collects what comes close together.
public struct Telling: Sendable {
    private var told: Set<String> = []
    private var waiting: [Need] = []
    private var since: Date?

    public init() {}

    public mutating func heard(_ needs: [Need], now: Date) {
        let wanted = needs.filter { [.hold, .conflict, .refused].contains($0.kind) }
        waiting.removeAll { old in
            if wanted.contains(where: { !Set($0.keys).isDisjoint(with: old.keys) }) { return false }
            // A partially read mount may return before we ever sent its review.
            if old.reviewID != nil { told.subtract(old.keys) }
            return true
        }
        for need in wanted where !told.isSuperset(of: need.keys) {
            told.formUnion(need.keys)
            waiting.removeAll { !Set($0.keys).isDisjoint(with: need.keys) }
            waiting.append(need)
            since = since ?? now
        }
        if waiting.isEmpty { since = nil }
    }

    public mutating func due(now: Date) -> [Need]? {
        guard let since, now.timeIntervalSince(since) >= 5 else { return nil }
        defer { (waiting, self.since) = ([], nil) }
        return waiting
    }
}
