import AppKit
import BonitoKit
@preconcurrency import UserNotifications

struct LogNotifier: Notifier {
    let log: (String) -> Void
    func tell(_ needs: [Need]) { log("notify \(needs.map(\.text).joined(separator: "; "))") }
}

/// Asks for permission the first time there is something to tell.
@MainActor
final class CenterNotifier: NSObject, Notifier, UNUserNotificationCenterDelegate {
    private let open: (Need) -> Void
    private let review: (UUID) -> Void
    private var pages: [String: Need] = [:]

    init(open: @escaping (Need) -> Void, review: @escaping (UUID) -> Void) {
        self.review = review
        self.open = open
        super.init()
        UNUserNotificationCenter.current().delegate = self
    }

    func tell(_ needs: [Need]) {
        guard let first = needs.first else { return }
        let content = UNMutableNotificationContent()
        content.title = needs.count == 1 ? "Bonito Drive" : "\(needs.count) things need you"
        content.body = needs.map { $0.reviewID == nil ? $0.text : "Review separate saves after a move" }.joined(separator: "\n")
        // Resolve the review against the current menu on click. Never archive its paths here.
        let id = (first.reviewID ?? UUID()).uuidString
        if first.reviewID == nil { pages[id] = first }
        let center = UNUserNotificationCenter.current()
        center.requestAuthorization(options: [.alert]) { granted, _ in
            if granted { center.add(UNNotificationRequest(identifier: id, content: content, trigger: nil)) }
        }
    }

    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter, didReceive response: UNNotificationResponse) async {
        let id = response.notification.request.identifier
        await MainActor.run {
            if let need = pages[id] { open(need) }
            else if let reviewID = UUID(uuidString: id) { review(reviewID) }
        }
    }

    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter, willPresent notification: UNNotification) async -> UNNotificationPresentationOptions {
        [.banner, .list]
    }
}
