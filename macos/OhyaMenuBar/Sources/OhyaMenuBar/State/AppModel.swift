import AppKit
import Foundation
import Observation
import OhyaMenuBarCore

enum PopoverSection: String, CaseIterable, Identifiable {
    case status
    case recall
    case devices

    var id: String { rawValue }

    var title: String {
        switch self {
        case .status: return "Status"
        case .recall: return "Recall"
        case .devices: return "Devices"
        }
    }
}

enum RecallAgentFilter: String, CaseIterable, Identifiable {
    case all = ""
    case claude = "claude-code"
    case codex = "codex"
    case pi = "pi"

    var id: String { rawValue }

    var title: String {
        switch self {
        case .all: return "All"
        case .claude: return "Claude"
        case .codex: return "Codex"
        case .pi: return "Pi"
        }
    }
}

@MainActor
@Observable
final class AppModel {
    private static let binaryOverrideKey = "ohya.binaryOverridePath"
    private static let notificationsEnabledKey = "ohya.notificationsEnabled"

    let clipboard = ClipboardGuard()
    let loginItem = LoginItemStore()
    private let runner = OhyaRunner()
    private let watcher = ObserveWatcher()
    private let notifier = Notifier()

    var selectedSection: PopoverSection = .status
    var isPopoverVisible = false

    var binaryOverridePath: String {
        didSet {
            UserDefaults.standard.set(binaryOverridePath, forKey: Self.binaryOverrideKey)
            binaryOverrideTask?.cancel()
            binaryOverrideTask = Task { [weak self] in
                try? await Task.sleep(for: .milliseconds(600))
                guard !Task.isCancelled else { return }
                await self?.refreshAll()
            }
        }
    }

    var notificationsEnabled: Bool {
        didSet {
            UserDefaults.standard.set(notificationsEnabled, forKey: Self.notificationsEnabledKey)
            if notificationsEnabled {
                Task { _ = await notifier.requestAuthorizationIfNeeded() }
            }
        }
    }

    private(set) var resolvedBinaryPath: String?
    private(set) var version: VersionData?
    private(set) var status: StatusData?
    private(set) var doctor: DoctorData?
    private(set) var usage: UsageData?
    private(set) var purgePlan: PurgeData?
    private(set) var lastError: OhyaRunnerError?
    private(set) var summary = StatusEvaluator.evaluate(status: nil, error: nil)

    private(set) var setupNeeded = false
    private(set) var bundledUpdate: VersionData?
    private var migrationUpdate: String?
    var updateRequiresMigration: Bool {
        migrationUpdate != nil && migrationUpdate == bundledUpdate?.version
    }
    private(set) var isUpdating = false
    private(set) var updateError: String?
    private(set) var isRunningSetup = false
    private(set) var setupReport: SetupReport?
    private(set) var setupError: String?
    private(set) var isSettingUpHub = false
    private(set) var hubSetupReport: SetupReport?
    private(set) var hubSetupError: String?

    private(set) var isRefreshing = false
    private var statusRefreshPending = false
    private(set) var isTogglingService = false
    private(set) var isExportingDiagnostics = false
    private(set) var transientMessage: String?
    private(set) var actionError: String?

    var searchQuery = ""
    var recallAgent: RecallAgentFilter = .all
    private(set) var recentSessions: [SessionSummary] = []
    private(set) var searchHits: [SearchHit] = []
    private(set) var isLoadingRecall = false
    private var recallGeneration = 0
    private(set) var recallError: String?
    var expandedSessionID: String?
    private(set) var expandedShowData: ShowData?
    private(set) var isLoadingPreview = false
    private var previewCache: [String: ShowData] = [:]

    private(set) var devicesData: DevicesListData?
    private(set) var activeInvite: DeviceInviteData?
    private(set) var inviteStatus: DeviceInviteStatus?
    private(set) var inviteStatusCheckFailed = false
    private(set) var isCreatingInvite = false
    private(set) var isLoadingDevices = false
    private(set) var devicesError: String?

    private(set) var logsData: LogsData?
    private(set) var isLoadingLogs = false
    var showingLogs = false
    var showingPurgeReview = false

    private var pollTask: Task<Void, Never>?
    private var searchTask: Task<Void, Never>?
    private var binaryOverrideTask: Task<Void, Never>?
    private var messageTask: Task<Void, Never>?
    private var lastSecondaryFetch: Date = .distantPast
    private var lastRemoteHubFetch: Date = .distantPast
    private var isFetchingRemoteHub = false
    private var previousSummary: StatusSummary?

    init() {
        self.binaryOverridePath = UserDefaults.standard.string(forKey: Self.binaryOverrideKey) ?? ""
        self.notificationsEnabled = UserDefaults.standard.bool(forKey: Self.notificationsEnabledKey)
        startLoop()
    }

    func startLoop() {
        pollTask?.cancel()
        pollTask = Task { [weak self] in
            guard let self else { return }
            await Task { await self.refreshAll() }.value
            await self.runPollLoop()
        }
    }

    private func restartPollCadence() {
        guard resolvedBinaryPath != nil || lastError != nil else { return }
        pollTask?.cancel()
        pollTask = Task { [weak self] in
            guard let self else { return }
            await self.runPollLoop()
        }
    }

    private func runPollLoop() async {
        while !Task.isCancelled {
            let delay: Duration = self.isPopoverVisible ? .seconds(4) : .seconds(60)
            try? await Task.sleep(for: delay)
            guard !Task.isCancelled else { break }
            await Task { await self.refreshStatus() }.value
        }
    }

    func setPopoverVisible(_ visible: Bool) {
        isPopoverVisible = visible
        restartPollCadence()
        guard visible else {
            previewCache = [:]
            return
        }
        Task {
            async let currentStatus: Void = refreshStatus()
            async let secondary: Void = refreshSecondaryIfStale()
            async let section: Void = refreshSelectedSection()
            _ = await (currentStatus, secondary, section)
        }
    }

    private func refreshSelectedSection() async {
        switch selectedSection {
        case .status:
            return
        case .recall:
            await refreshRecall()
        case .devices:
            await refreshDevices()
        }
    }

    func selectSection(_ section: PopoverSection) {
        selectedSection = section
        switch section {
        case .status:
            Task { await refreshSecondaryIfStale() }
        case .recall:
            Task { await refreshRecall() }
        case .devices:
            Task { await refreshDevices() }
        }
    }

    func refreshAll() async {
        resolveBinary()
        async let versions: Void = refreshVersionAndBundledUpdate()
        async let setup: Void = refreshSetupNeeded()
        async let currentStatus: Void = refreshStatus()
        _ = await (versions, setup, currentStatus)
        if !setupNeeded {
            await refreshSecondary(force: true)
        }
    }

    private func refreshVersionAndBundledUpdate() async {
        await refreshVersion()
        await refreshBundledUpdate()
    }

    private func refreshBundledUpdate() async {
        bundledUpdate = nil
        guard let bundled = BinaryLocator.bundledBinary(),
              let installed = version,
              resolvedBinaryPath == BinaryLocator.defaultCandidates().first,
              let response: CLIResponse<VersionData> = try? await runner.runJSON(
                  binaryPath: bundled,
                  arguments: ["version", "--json"],
                  timeout: 5
              ),
              ReleaseVersion.isNewer(response.data.version, than: installed.version)
        else { return }
        bundledUpdate = response.data
    }

    func installBundledUpdate() async {
        guard let bundled = BinaryLocator.bundledBinary(),
              let update = bundledUpdate,
              resolvedBinaryPath == BinaryLocator.defaultCandidates().first,
              !isUpdating else { return }
        var arguments = SetupCommand.arguments(
            binaryPath: bundled,
            bundleExecutableDir: (bundled as NSString).deletingLastPathComponent,
            joinCodeVariable: nil
        )
        if !updateRequiresMigration {
            arguments.append("--no-migrate")
        }
        migrationUpdate = nil
        isUpdating = true
        defer { isUpdating = false }
        updateError = nil
        do {
            let response: CLIResponse<SetupReport> = try await runner.runJSON(
                binaryPath: bundled,
                arguments: arguments,
                timeout: nil,
                acceptReportOnFailure: true
            )
            if response.data.isComplete {
                showTransientMessage("ohya is updated")
            } else if let migration = response.data.migrationRequired {
                migrationUpdate = update.version
                updateError = migration.detail
            } else {
                updateError = CopyFormatter.setupReport(response.data)
            }
        } catch let err as OhyaRunnerError {
            updateError = err.copyableText
        } catch {
            updateError = error.localizedDescription
        }
        await refreshAll()
    }

    private func refreshSetupNeeded() async {
        guard let binary = resolvedBinaryPath else { return }
        if let response: CLIResponse<ServiceStatusData> = try? await runner.runJSON(
            binaryPath: binary,
            arguments: ["service", "status", "--json"],
            timeout: 10
        ) {
            setupNeeded = !response.data.installed
        }
    }

    func runSetup(joinCode: String?) async {
        guard resolvedBinaryPath != nil, !isRunningSetup else { return }
        isRunningSetup = true
        defer { isRunningSetup = false }
        setupError = nil
        setupReport = nil

        let code = joinCode?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        (setupReport, setupError) = await performSetup(joinCode: code.isEmpty ? nil : code, hub: false)
        if let report = setupReport, report.isComplete {
            showTransientMessage(report.completionMessage)
        }
        await refreshAll()
    }

    func setUpHub() async {
        guard resolvedBinaryPath != nil, !isSettingUpHub else { return }
        isSettingUpHub = true
        defer { isSettingUpHub = false }
        hubSetupError = nil
        hubSetupReport = nil
        devicesError = nil

        (hubSetupReport, hubSetupError) = await performSetup(joinCode: nil, hub: true)
        if let report = hubSetupReport, report.isComplete {
            hubSetupReport = nil
            showTransientMessage("This Mac is now a hub")
        }
        await refreshAll()
    }

    private func performSetup(joinCode: String?, hub: Bool) async -> (SetupReport?, String?) {
        guard let binary = resolvedBinaryPath else { return (nil, nil) }
        let arguments = SetupCommand.arguments(
            binaryPath: binary,
            bundleExecutableDir: Bundle.main.executableURL?.deletingLastPathComponent().path,
            joinCodeVariable: joinCode == nil ? nil : SetupCommand.joinCodeVariable,
            hub: hub
        )
        do {
            let response: CLIResponse<SetupReport> = try await runner.runJSON(
                binaryPath: binary,
                arguments: arguments,
                timeout: nil,
                environment: joinCode.map { [SetupCommand.joinCodeVariable: $0] } ?? [:],
                acceptReportOnFailure: true
            )
            return (response.data, nil)
        } catch let err as OhyaRunnerError {
            return (nil, err.copyableText)
        } catch {
            return (nil, error.localizedDescription)
        }
    }

    private func resolveBinary() {
        switch BinaryLocator.resolve(overridePath: binaryOverridePath) {
        case .success(let path):
            resolvedBinaryPath = path
            if case .binaryNotFound = lastError {
                lastError = nil
            }
        case .failure(let err):
            resolvedBinaryPath = nil
            lastError = err
            updateSummary()
        }
    }

    private func refreshVersion() async {
        guard let binary = resolvedBinaryPath else { return }
        if let response: CLIResponse<VersionData> = try? await runner.runJSON(
            binaryPath: binary,
            arguments: ["version", "--json"],
            timeout: 5
        ) {
            version = response.data
        }
    }

    func refreshStatus() async {
        if isRefreshing {
            statusRefreshPending = true
            return
        }
        isRefreshing = true
        defer { isRefreshing = false }
        repeat {
            statusRefreshPending = false
            await performStatusRefresh()
        } while statusRefreshPending
    }

    private func performStatusRefresh() async {
        if resolvedBinaryPath == nil {
            resolveBinary()
        }
        guard let binary = resolvedBinaryPath else { return }
        if setupNeeded {
            await refreshSetupNeeded()
        }

        do {
            let statusResp: CLIResponse<StatusData> = try await runner.runJSON(
                binaryPath: binary,
                arguments: ["status", "--json"],
                timeout: 10,
                acceptDegradedExit3: true
            )
            var next = statusResp.data
            if next.remoteHub == nil, next.topology.mode == "remote" {
                next.remoteHub = status?.remoteHub
            }
            status = next
            lastError = nil
            if isPopoverVisible, next.topology.mode == "remote" {
                Task { await refreshRemoteHubIfDue(binary: binary) }
            }

            let observeDir = (statusResp.data.topology.stateDir as NSString).appendingPathComponent("observe")
            watcher.watch(directory: observeDir) { [weak self] in
                Task { @MainActor [weak self] in
                    await self?.refreshStatus()
                }
            }
        } catch is CancellationError {
            return
        } catch let err as OhyaRunnerError {
            lastError = err
        } catch {
            lastError = .processLaunchFailed(error.localizedDescription)
        }

        updateSummary()
    }

    private func refreshRemoteHubIfDue(binary: String) async {
        guard !isFetchingRemoteHub, Date().timeIntervalSince(lastRemoteHubFetch) >= 15 else { return }
        isFetchingRemoteHub = true
        defer { isFetchingRemoteHub = false }
        lastRemoteHubFetch = Date()
        if let response: CLIResponse<StatusData> = try? await runner.runJSON(
            binaryPath: binary,
            arguments: ["status", "--json", "--remote"],
            timeout: 18,
            acceptDegradedExit3: true
        ), let remoteHub = response.data.remoteHub, status?.topology.mode == "remote" {
            status?.remoteHub = remoteHub
        }
    }

    private func refreshSecondaryIfStale() async {
        if Date().timeIntervalSince(lastSecondaryFetch) > 60 {
            await refreshSecondary(force: false)
        }
    }

    func refreshSecondary(force: Bool) async {
        guard let binary = resolvedBinaryPath else { return }
        if !force && Date().timeIntervalSince(lastSecondaryFetch) <= 60 {
            return
        }
        lastSecondaryFetch = Date()

        async let usageRefresh: Void = refreshUsage(binary: binary)
        async let doctorRefresh: Void = refreshDoctor(binary: binary)
        async let purgeRefresh: Void = refreshPurgePlan(binary: binary)
        _ = await (usageRefresh, doctorRefresh, purgeRefresh)
    }

    private func refreshUsage(binary: String) async {
        if let usageResp: CLIResponse<UsageData> = try? await runner.runJSON(
            binaryPath: binary,
            arguments: ["usage", "--since", "24h", "--json"],
            timeout: 12
        ) {
            usage = usageResp.data
        }
    }

    private func refreshPurgePlan(binary: String) async {
        if !summary.isRemote {
            if let purgeResp: CLIResponse<PurgeData> = try? await runner.runJSON(
                binaryPath: binary,
                arguments: ["purge", "--marked", "tags.garbage", "--json"],
                timeout: 10
            ) {
                purgePlan = purgeResp.data
            }
        } else {
            purgePlan = nil
        }
    }

    private func refreshDoctor(binary: String) async {
        if let doctorResp: CLIResponse<DoctorData> = try? await runner.runJSON(
            binaryPath: binary,
            arguments: ["doctor", "--json"],
            timeout: 15,
            acceptReportOnFailure: true
        ) {
            doctor = doctorResp.data
        }
    }

    func toggleService() async {
        guard let binary = resolvedBinaryPath, !isTogglingService, !setupNeeded else { return }
        isTogglingService = true
        defer { isTogglingService = false }
        actionError = nil

        let action = summary.isPaused ? "start" : "stop"
        do {
            let resp: CLIResponse<ServiceStatusData> = try await runner.runJSON(
                binaryPath: binary,
                arguments: ["service", action, "--json"],
                timeout: 20
            )
            showTransientMessage(resp.data.running ? "Capture resumed" : "Capture paused")
            await refreshStatus()
        } catch let err as OhyaRunnerError {
            showActionError(err.copyableText)
        } catch {
            showActionError(error.localizedDescription)
        }
    }

    func scheduleRecallSearch() {
        searchTask?.cancel()
        searchTask = Task { [weak self] in
            try? await Task.sleep(for: .milliseconds(220))
            guard !Task.isCancelled else { return }
            await self?.loadRecall()
        }
    }

    func refreshRecall() async {
        searchTask?.cancel()
        let task = Task { [weak self] in
            guard let self else { return }
            await self.loadRecall()
        }
        searchTask = task
        await task.value
    }

    private func loadRecall() async {
        guard let binary = resolvedBinaryPath else { return }
        recallGeneration += 1
        let generation = recallGeneration
        isLoadingRecall = true
        recallError = nil

        let formatted = FTSQueryFormatter.format(searchQuery)
        var agentArgs: [String] = []
        if recallAgent != .all {
            agentArgs = ["--agent", recallAgent.rawValue]
        }
        do {
            if formatted.isEmpty {
                let resp: CLIResponse<SessionsData> = try await runner.runJSON(
                    binaryPath: binary,
                    arguments: ["sessions", "--limit", "12", "--json"] + agentArgs,
                    timeout: 10
                )
                guard generation == recallGeneration else { return }
                recentSessions = resp.data.sessions
                searchHits = []
            } else {
                let resp: CLIResponse<SearchData> = try await runner.runJSON(
                    binaryPath: binary,
                    arguments: ["search", formatted, "--json"] + agentArgs,
                    timeout: 10
                )
                guard generation == recallGeneration else { return }
                searchHits = resp.data.matches
            }
        } catch is CancellationError {
            return
        } catch let err as OhyaRunnerError {
            guard generation == recallGeneration else { return }
            recallError = err.copyableText
        } catch {
            guard generation == recallGeneration else { return }
            recallError = error.localizedDescription
        }
        isLoadingRecall = false
    }

    func toggleSessionPreview(_ sessionID: String) async {
        if expandedSessionID == sessionID {
            expandedSessionID = nil
            expandedShowData = nil
            return
        }
        guard let binary = resolvedBinaryPath else { return }
        expandedSessionID = sessionID
        if let cached = previewCache[sessionID] {
            expandedShowData = cached
            return
        }
        expandedShowData = nil
        isLoadingPreview = true
        defer { isLoadingPreview = false }

        if let resp: CLIResponse<ShowData> = try? await runner.runJSON(
            binaryPath: binary,
            arguments: ["show", sessionID, "--last", "6", "--json"],
            timeout: 10
        ) {
            previewCache[sessionID] = resp.data
            if expandedSessionID == sessionID {
                expandedShowData = resp.data
            }
        }
    }

    func copyHandoffPrompt(for session: SessionSummary) {
        clipboard.copyText(HandoffPromptBuilder.build(for: session))
    }

    func copyHandoffPrompt(for hit: SearchHit) {
        clipboard.copyText(HandoffPromptBuilder.build(for: hit))
    }

    func refreshDevices() async {
        guard let binary = resolvedBinaryPath else { return }
        if summary.isRemote {
            await refreshDoctor(binary: binary)
            return
        }
        isLoadingDevices = true
        devicesError = nil
        defer { isLoadingDevices = false }

        do {
            let resp: CLIResponse<DevicesListData> = try await runner.runJSON(
                binaryPath: binary,
                arguments: ["devices", "list", "--json"],
                timeout: 10
            )
            devicesData = resp.data
        } catch let err as OhyaRunnerError {
            devicesError = err.copyableText
        } catch {
            devicesError = error.localizedDescription
        }
    }

    func createDeviceInvite() async {
        guard let binary = resolvedBinaryPath, status != nil, !isCreatingInvite else { return }
        let remote = summary.isRemote
        var arguments = ["devices", "invite", "--json"]
        if remote { arguments.append("--remote") }
        isCreatingInvite = true
        devicesError = nil
        defer { isCreatingInvite = false }
        do {
            let resp: CLIResponse<DeviceInviteData> = try await runner.runJSON(
                binaryPath: binary,
                arguments: arguments,
                timeout: remote ? 25 : 10
            )
            inviteStatus = nil
            inviteStatusCheckFailed = false
            activeInvite = resp.data
            if !remote { await refreshDevices() }
        } catch let err as OhyaRunnerError {
            devicesError = err.copyableText
        } catch {
            devicesError = error.localizedDescription
        }
    }

    func watchInviteStatus() async {
        guard let invite = activeInvite, let id = invite.id, let binary = resolvedBinaryPath else { return }
        while !Task.isCancelled, isPopoverVisible, activeInvite?.id == id, inviteStatus?.state != .used {
            do {
                let resp: CLIResponse<DeviceInviteStatus> = try await runner.runJSON(
                    binaryPath: binary,
                    arguments: ["devices", "invite-status", id, "--json"],
                    timeout: 25
                )
                guard !Task.isCancelled, activeInvite?.id == id else { return }
                inviteStatus = resp.data
                inviteStatusCheckFailed = false
                if resp.data.state != .open { return }
            } catch {
                guard !Task.isCancelled, activeInvite?.id == id else { return }
                inviteStatusCheckFailed = true
                if let runnerError = error as? OhyaRunnerError,
                   case .commandFailed(let code, _, _, _) = runnerError,
                   code == "invite_unavailable" || code == "unauthorized" { return }
                if DisplayFormat.countdown(untilRFC3339: invite.expiresAt) == "Expired" { return }
            }
            try? await Task.sleep(for: .seconds(5))
        }
    }

    func copyInviteCode() {
        guard let invite = activeInvite,
              inviteStatus?.state != .used,
              inviteStatus?.state != .expired,
              DisplayFormat.countdown(untilRFC3339: invite.expiresAt) != "Expired" else { return }
        clipboard.copySecret(invite.code)
        showTransientMessage("Join code copied (auto-clears in 60s)")
    }

    func copyJoinCommand() {
        clipboard.copyText("curl -fsSL https://github.com/nibzard/ohya/releases/latest/download/install.sh | sh -s -- --join")
        showTransientMessage("Join command copied")
    }

    func revokeDevice(_ deviceID: String) async {
        guard let binary = resolvedBinaryPath else { return }
        devicesError = nil
        do {
            let _: CLIResponse<DeviceRevokeData> = try await runner.runJSON(
                binaryPath: binary,
                arguments: ["devices", "revoke", deviceID, "--json"],
                timeout: 10
            )
            showTransientMessage("Revoked \(DisplayFormat.shortID(deviceID))")
            await refreshDevices()
        } catch let err as OhyaRunnerError {
            devicesError = err.copyableText
        } catch {
            devicesError = error.localizedDescription
        }
    }

    func applyMarkedPurge() async {
        guard let binary = resolvedBinaryPath else { return }
        actionError = nil
        do {
            let resp: CLIResponse<PurgeData> = try await runner.runJSON(
                binaryPath: binary,
                arguments: ["purge", "--marked", "tags.garbage", "--apply", "--json"],
                timeout: 30
            )
            purgePlan = nil
            showingPurgeReview = false
            showTransientMessage("Purged \(resp.data.sessions.count) sessions")
            await refreshStatus()
            await refreshSecondary(force: true)
        } catch let err as OhyaRunnerError {
            showActionError(err.copyableText)
        } catch {
            showActionError(error.localizedDescription)
        }
    }

    func openLogs() async {
        showingLogs = true
        guard let binary = resolvedBinaryPath else { return }
        isLoadingLogs = true
        defer { isLoadingLogs = false }
        if let resp: CLIResponse<LogsData> = try? await runner.runJSON(
            binaryPath: binary,
            arguments: ["logs", "--since", "24h", "--level", "warn", "--limit", "30", "--json"],
            timeout: 10,
            acceptDegradedExit3: true
        ) {
            logsData = resp.data
        }
    }

    func exportDiagnostics() async {
        guard let binary = resolvedBinaryPath, !isExportingDiagnostics else { return }
        NSApp.activate(ignoringOtherApps: true)
        let panel = NSSavePanel()
        panel.title = "Export ohya Diagnostics"
        panel.nameFieldStringValue = "ohya-diagnostics.json"
        panel.canCreateDirectories = true
        guard panel.runModal() == .OK, let destination = panel.url else { return }

        isExportingDiagnostics = true
        defer { isExportingDiagnostics = false }
        actionError = nil

        do {
            let result = try await runner.runRaw(
                binaryPath: binary,
                arguments: ["diagnose", "--force", "--output", destination.path],
                timeout: 30
            )
            if result.exitCode == 0 || result.exitCode == 3 {
                NSWorkspace.shared.activateFileViewerSelecting([destination])
                showTransientMessage("Diagnostics saved")
            } else {
                let stderrText = String(data: result.stderr, encoding: .utf8)?
                    .trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
                showActionError(stderrText.isEmpty ? "Diagnostics export failed (exit \(result.exitCode))" : stderrText)
            }
        } catch let err as OhyaRunnerError {
            showActionError(err.copyableText)
        } catch {
            showActionError(error.localizedDescription)
        }
    }

    func copyText(_ text: String, notice: String? = nil) {
        clipboard.copyText(text)
        if let notice {
            showTransientMessage(notice)
        }
    }

    func copyStatusSummary(showNotice: Bool = false) {
        let text = CopyFormatter.statusSummary(
            version: version,
            binaryPath: resolvedBinaryPath,
            setupNeeded: setupNeeded,
            summary: summary,
            status: status,
            doctor: doctor,
            lastError: lastError,
            updateError: updateError,
            actionError: actionError
        )
        copyText(text, notice: showNotice ? "Status copied" : nil)
    }

    func showActionError(_ message: String) {
        actionError = message
    }

    func clearActionError() {
        actionError = nil
    }

    func showTransientMessage(_ message: String) {
        messageTask?.cancel()
        transientMessage = message
        messageTask = Task { [weak self] in
            try? await Task.sleep(for: .seconds(2.5))
            guard !Task.isCancelled else { return }
            self?.transientMessage = nil
        }
    }

    private func updateSummary() {
        let next = StatusEvaluator.evaluate(status: status, error: lastError)
        if let alert = StatusEvaluator.transitionAlert(previous: previousSummary, current: next) {
            notifier.send(alert, enabled: notificationsEnabled)
        }
        previousSummary = next
        summary = next
    }
}
