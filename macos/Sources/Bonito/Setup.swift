import AppKit
import BonitoKit
import SwiftUI

@MainActor @Observable
final class SetupModel {
    enum Stage: Equatable {
        case ask
        case ready(drive: String, folder: String?)
        /// The app runs where it cannot stay.
        case misplaced
    }

    var name = "Drive"
    var link = "" {
        didSet { if !link.isEmpty { joining = true } }
    }
    var joining = false {
        didSet { if oldValue != joining { error = nil } }
    }
    /// Asked for only after the name of this Mac's user turned out to be taken.
    var ownName: String?
    /// The server whose access has ended, when that is why the window is open.
    var signIn: String?
    var stage = Stage.ask
    var progress: String?
    var error: String?
    var openAtLogin = false
    var chooseFolder: () -> Void = {}
    var showInFinder: () -> Void = {}
    var openWindow: () -> Void = {}
    var setLogin: @MainActor (Bool) -> Void = { _ in }
    var start: (String) -> Void = { _ in }
    var join: (String, String?) -> Void = { _, _ in }

    func ask(signIn: String?) {
        stage = .ask
        link = ""
        ownName = nil
        self.signIn = signIn
        joining = signIn != nil
        error = nil
    }

    /// The invitation may already be spent. Retry only the Finder step.
    func putInFinder(_ drive: String, folder: String?, engine: Engine) async -> MountResult? {
        progress = "Putting it in Finder…"
        error = nil
        do {
            return try await engine.mount(drive, folder: folder)
        } catch {
            if error.localizedDescription.contains("Choose an empty or new folder.") {
                self.error = "That location already has files. Choose an empty folder or create a new one. Your files will stay where they are."
            } else {
                self.error = "Bonito couldn’t show this drive in Finder. Try another folder or open the drive in a window."
            }
            return nil
        }
    }

    func submitStart() {
        let trimmed = name.trimmingCharacters(in: .whitespaces)
        if trimmed.isEmpty { error = "Give the drive a name." } else { start(trimmed) }
    }

    func submitJoin() {
        let name = ownName?.trimmingCharacters(in: .whitespaces)
        do { join(try JoinLink.check(link), name?.isEmpty == false ? name : nil) } catch { self.error = error.localizedDescription }
    }
}

struct SetupView: View {
    @Bindable var model: SetupModel
    private enum Field { case drive, link, name }
    @FocusState private var focus: Field?

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            header
            switch model.stage {
            case .ask: ask
            case .ready(_, let folder): ready(folder)
            case .misplaced: misplaced
            }
        }
        .frame(width: 390)
        .background(Color(nsColor: Look.paper))
    }

    private var header: some View {
        HStack(spacing: 12) {
            MarkTile().frame(width: 32, height: 32).accessibilityHidden(true)
            Group {
                if case .ready(let drive, _) = model.stage {
                    Text(model.error == nil && model.progress == nil ? "\(clip(drive)) is ready" : clip(drive))
                } else {
                    Text("Bonito Drive")
                }
            }
            .font(.title2.weight(.semibold))
            .fixedSize(horizontal: false, vertical: true)
        }
        .padding(.horizontal, 32)
        .padding(.top, 40)
    }

    private var ask: some View {
        VStack(alignment: .leading, spacing: 14) {
            if let server = model.signIn {
                Text("Sign in to \(clip(server, to: 40)) again")
                    .font(.headline)
                    .fixedSize(horizontal: false, vertical: true)
            } else {
                Picker("Set up a drive", selection: $model.joining) {
                    Text("New Drive on This Mac").tag(false)
                    Text("Join with a Link").tag(true)
                }
                .pickerStyle(.segmented)
                .labelsHidden()
            }
            HStack(alignment: .lastTextBaseline, spacing: 8) {
                if model.joining {
                    VStack(spacing: 8) {
                        field("Invite link", text: $model.link,
                              prompt: model.signIn == nil ? "Paste an invite link" : "Paste a new invite link from its owner",
                              action: model.submitJoin)
                            .focused($focus, equals: .link)
                        if model.ownName != nil {
                            field("Your name", text: Binding(get: { model.ownName ?? "" }, set: { model.ownName = $0 }),
                                  prompt: "Your name", action: model.submitJoin)
                                .focused($focus, equals: .name)
                        }
                    }
                    wide(model.signIn == nil ? "Join" : "Sign In", primary: true, action: model.submitJoin)
                } else {
                    field("Drive name", text: $model.name, prompt: "Drive name", action: model.submitStart)
                        .focused($focus, equals: .drive)
                    wide("Start", primary: true, action: model.submitStart)
                }
            }
            if let progress = model.progress {
                HStack(spacing: 8) {
                    ProgressView().controlSize(.small)
                    Text(progress).foregroundStyle(.secondary)
                }
            } else if let error = model.error {
                HStack(alignment: .top, spacing: 8) {
                    Image(systemName: "exclamationmark.circle.fill").accessibilityHidden(true)
                    let message = Text(error).textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
                    ViewThatFits(in: .vertical) {
                        message
                        ScrollView { message }.frame(height: 112)
                    }
                    .frame(maxHeight: 112, alignment: .topLeading)
                    .fixedSize(horizontal: false, vertical: true)
                }
                .foregroundStyle(Color(nsColor: Look.red))
            }
        }
        .disabled(model.progress != nil)
        .onChange(of: model.joining, initial: true) { focus = model.joining ? .link : .drive }
        .onChange(of: model.ownName != nil) { if model.ownName != nil { focus = .name } }
        .padding(.horizontal, 32)
        .padding(.top, 22)
        .padding(.bottom, 28)
    }

    private func ready(_ folder: String?) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            if let message = model.progress ?? model.error {
                Text(message)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.bottom, 16)
            }
            HStack(spacing: 10) {
                if folder != nil {
                    wide("Show in Finder", primary: true, action: model.showInFinder)
                } else if model.error != nil {
                    wide("Choose Folder…", primary: true, action: model.chooseFolder)
                }
                wide("Open in Window", primary: folder == nil && model.error == nil, action: model.openWindow)
            }
            .disabled(model.progress != nil)
            Toggle("Open Bonito Drive at login", isOn: Binding(get: { model.openAtLogin }, set: model.setLogin))
                .toggleStyle(.checkbox)
                .padding(.top, 24)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, 32)
        .padding(.top, 16)
        .padding(.bottom, 28)
    }

    private var misplaced: some View {
        VStack(alignment: .leading, spacing: 24) {
            Text("Move Bonito Drive to your Applications folder, then open it from there.")
                .font(.system(size: 15, weight: .semibold))
                .fixedSize(horizontal: false, vertical: true)
            wide("Show in Finder", primary: true, action: model.showInFinder)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, 32)
        .padding(.top, 28)
        .padding(.bottom, 28)
    }

    @ViewBuilder private func wide(_ title: String, primary: Bool, action: @escaping () -> Void) -> some View {
        let button = Button(title, action: action).controlSize(.large)
        if primary {
            button.buttonStyle(.borderedProminent).keyboardShortcut(.defaultAction)
        } else {
            button.buttonStyle(.bordered)
        }
    }

    private func field(_ label: String, text: Binding<String>, prompt: String, action: @escaping () -> Void) -> some View {
        TextField(prompt, text: text)
            .textFieldStyle(.roundedBorder)
            .controlSize(.large)
            .onSubmit(action)
            .accessibilityLabel(label)
    }
}

/// The mark as the console draws it, coming in from the right of its tile.
struct MarkTile: View {
    var body: some View {
        ZStack {
            Color(nsColor: Look.tile)
            Fish().fill(Color(nsColor: Look.fish), style: FillStyle(eoFill: true))
        }
        .clipShape(RoundedRectangle(cornerRadius: 8))
    }

    private struct Fish: Shape {
        func path(in rect: CGRect) -> Path {
            let scale = rect.height * 0.64 / 13
            var fit = CGAffineTransform(translationX: rect.maxX - 16 * scale, y: rect.minY + rect.height * 0.18 - 0.5 * scale).scaledBy(x: scale, y: scale)
            return Path(Mark.body.copy(using: &fit) ?? Mark.body)
        }
    }
}

@MainActor
func setupPanel(_ view: SetupView) -> NSWindow {
    let window = NSWindow(contentViewController: NSHostingController(rootView: view))
    window.styleMask = [.titled, .closable, .fullSizeContentView]
    window.titlebarAppearsTransparent = true
    window.titleVisibility = .hidden
    window.title = "Set up Bonito Drive"
    window.backgroundColor = Look.paper
    window.isReleasedWhenClosed = false
    window.center()
    return window
}
