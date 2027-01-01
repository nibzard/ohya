import Foundation

public enum FTSQueryFormatter {
    private static let explicitOperators: Set<String> = ["AND", "OR", "NOT", "NEAR"]

    public static func format(_ raw: String) -> String {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return "" }
        if trimmed.contains("\"") {
            return trimmed
        }
        let tokens = trimmed.split(whereSeparator: { $0.isWhitespace }).map(String.init)
        return tokens.map { token in
            if explicitOperators.contains(token) {
                return token
            }
            if tokenNeedsQuoting(token) {
                return "\"\(token)\""
            }
            return token
        }.joined(separator: " ")
    }

    private static func tokenNeedsQuoting(_ token: String) -> Bool {
        for scalar in token.unicodeScalars {
            if CharacterSet.alphanumerics.contains(scalar) || scalar == "_" || scalar == "*" {
                continue
            }
            return true
        }
        return false
    }
}

public enum HandoffPromptBuilder {
    public static func build(for session: SessionSummary) -> String {
        let scope = projectDisplayName(repo: session.repo, cwd: session.cwd)
        let activeNote: String
        if session.settled == false {
            activeNote = " This session was active in the last 10 minutes, so query events directly instead of events_settled."
        } else {
            activeNote = ""
        }
        return "Use ohya to inspect session \(session.id) (\(session.agent), \(scope)). Summarize what was decided, what was tried or failed, and what remains unfinished. Cite event IDs and verify against current files before continuing.\(activeNote)"
    }

    public static func build(for hit: SearchHit) -> String {
        let scope = projectDisplayName(repo: hit.repo, cwd: hit.cwd)
        return "Use ohya to inspect event \(hit.eventID) in session \(hit.sessionID) (\(hit.agent), \(scope)) and its surrounding context. Summarize the diagnosis, decisions, and remaining work, citing event IDs."
    }

    public static func projectDisplayName(repo: String?, cwd: String?) -> String {
        if let repo, !repo.isEmpty {
            let parts = repo.split(separator: "/")
            if parts.count >= 2 {
                return parts.suffix(2).joined(separator: "/")
            }
            return repo
        }
        if let cwd, !cwd.isEmpty {
            let name = URL(fileURLWithPath: cwd).lastPathComponent
            if !name.isEmpty {
                return name
            }
        }
        return "workspace"
    }
}

public enum MenuBarIconState: String, Sendable, Equatable {
    case caughtUp
    case syncing
    case degraded
    case paused
    case unavailable

    public var accessibilityLabel: String {
        switch self {
        case .caughtUp: return "ohya: caught up"
        case .syncing: return "ohya: syncing memory"
        case .degraded: return "ohya: attention needed"
        case .paused: return "ohya: capture paused"
        case .unavailable: return "ohya: CLI unavailable"
        }
    }

    public var shortStatusLabel: String {
        switch self {
        case .caughtUp: return "Caught up"
        case .syncing: return "Syncing"
        case .degraded: return "Attention"
        case .paused: return "Paused"
        case .unavailable: return "Unavailable"
        }
    }
}

public struct TransitionAlert: Sendable, Equatable {
    public let identifier: String
    public let title: String
    public let body: String
}

public struct StatusSummary: Sendable, Equatable {
    public let iconState: MenuBarIconState
    public let topologyLabel: String
    public let isHub: Bool
    public let isRemote: Bool
    public let totalBacklogBytes: Double
    public let stoppedSources: Int
    public let activeSources: Int
    public let warnings: [StatusFinding]
    public let isPaused: Bool

    public var actionableWarnings: [StatusFinding] {
        warnings.filter { !StatusEvaluator.backlogFindingCodes.contains($0.code) }
    }

    static func unavailable(_ topologyLabel: String) -> StatusSummary {
        StatusSummary(
            iconState: .unavailable,
            topologyLabel: topologyLabel,
            isHub: false,
            isRemote: false,
            totalBacklogBytes: 0,
            stoppedSources: 0,
            activeSources: 0,
            warnings: [],
            isPaused: false
        )
    }
}

public enum StatusEvaluator {
    static let backlogFindingCodes: Set<String> = ["pending_backlog", "upload_backlog"]

    public static func evaluate(status: StatusData?, error: OhyaRunnerError?) -> StatusSummary {
        guard let status else {
            return .unavailable(error == nil ? "Starting" : "Not connected")
        }

        let isRemote = status.topology.mode == "remote"
        let hasHubService = status.topology.services?.contains(where: { $0.name == "hub-service" }) ?? false
        let hasServeInstance = status.instances.contains(where: { $0.roles.contains("serve") })
        let isHub = !isRemote && (hasHubService || hasServeInstance)

        let topologyLabel: String
        if isRemote {
            topologyLabel = "Joined"
        } else if isHub {
            topologyLabel = "Hub"
        } else {
            topologyLabel = "Local"
        }

        var backlogBytes = 0.0
        var stopped = 0
        var active = 0
        for instance in status.instances {
            if let s = instance.sources.stopped {
                stopped += Int(s)
            }
            if let a = instance.sources.active {
                active += Int(a)
            }
            if let b = instance.backlog {
                backlogBytes += max(0, b.pendingCompleteBytes ?? 0)
                if let upload = b.uploadBytes {
                    for (_, value) in upload {
                        backlogBytes += max(0, value)
                    }
                }
            }
        }

        let warnings = status.findings.filter { $0.severity == "warn" || $0.severity == "error" }
        let servicePaused = status.topology.services?.contains(where: {
            $0.name == "service" && $0.loaded == false && $0.running == false
        }) ?? false
        let captureRunning = status.instances.contains(where: {
            ($0.roles.contains("ingest") || $0.roles.contains("join")) && $0.process == "running"
        })

        let iconState: MenuBarIconState
        if error != nil {
            iconState = .unavailable
        } else if servicePaused && !captureRunning {
            iconState = .paused
        } else if warnings.contains(where: { !backlogFindingCodes.contains($0.code) }) || stopped > 0 {
            iconState = .degraded
        } else if backlogBytes > 0 {
            iconState = .syncing
        } else {
            iconState = .caughtUp
        }

        return StatusSummary(
            iconState: iconState,
            topologyLabel: topologyLabel,
            isHub: isHub,
            isRemote: isRemote,
            totalBacklogBytes: backlogBytes,
            stoppedSources: stopped,
            activeSources: active,
            warnings: warnings,
            isPaused: servicePaused
        )
    }

    public static func transitionAlert(previous: StatusSummary?, current: StatusSummary) -> TransitionAlert? {
        guard let previous else { return nil }
        if current.stoppedSources > 0 && previous.stoppedSources == 0 {
            return TransitionAlert(
                identifier: "ohya.source.stopped",
                title: "ohya source stopped",
                body: "\(current.stoppedSources) session source stopped on a malformed or oversized record. Open ohya for the fix."
            )
        }
        let hadDown = previous.warnings.contains(where: { $0.code == "instance_terminated" || $0.code == "no_instances" })
        let hasDown = current.warnings.contains(where: { $0.code == "instance_terminated" || $0.code == "no_instances" })
        if hasDown && !hadDown && !current.isPaused {
            return TransitionAlert(
                identifier: "ohya.service.down",
                title: "ohya capture is not running",
                body: "The background memory process stopped unexpectedly. Open ohya to restart or inspect logs."
            )
        }
        return nil
    }
}

public enum SessionOrigin: Sendable, Equatable {
    case thisMac
    case hub
    case device(String)

    public static func resolve(deviceID: String, status: StatusData?) -> SessionOrigin {
        if let local = status?.topology.deviceID, deviceID == local {
            return .thisMac
        }
        if status?.topology.mode == "remote", let hub = status?.remoteHub?.hub {
            if hub.localIngestDeviceIDs?.contains(deviceID) ?? (deviceID == hub.deviceID) {
                return .hub
            }
        }
        return .device(DisplayFormat.shortID(deviceID))
    }

    public var label: String {
        switch self {
        case .thisMac:
            return "This Mac"
        case .hub:
            return "Hub"
        case .device(let shortID):
            return shortID
        }
    }
}

public enum DisplayFormat {
    public static func bytes(_ value: Double) -> String {
        if value < 1024 {
            return "\(Int(value)) B"
        }
        let units = ["KB", "MB", "GB", "TB"]
        var current = value / 1024.0
        var index = 0
        while current >= 1024.0 && index < units.count - 1 {
            current /= 1024.0
            index += 1
        }
        if current >= 100 {
            return String(format: "%.0f %@", current, units[index])
        }
        return String(format: "%.1f %@", current, units[index])
    }

    public static func relativeAge(fromEpochMS ms: Int64, nowMS: Int64 = Int64(Date().timeIntervalSince1970 * 1000)) -> String {
        let delta = max(0, (nowMS - ms) / 1000)
        if delta < 5 { return "just now" }
        if delta < 60 { return "\(delta)s ago" }
        let minutes = delta / 60
        if minutes < 60 { return "\(minutes)m ago" }
        let hours = minutes / 60
        if hours < 24 { return "\(hours)h ago" }
        let days = hours / 24
        return "\(days)d ago"
    }

    public static func shortID(_ id: String) -> String {
        if id.count <= 8 { return id }
        return String(id.prefix(8))
    }

    public static func agentDisplayName(_ agent: String) -> String {
        switch agent {
        case "claude-code": return "Claude Code"
        case "codex": return "Codex"
        case "pi": return "Pi"
        case "antigravity": return "Antigravity"
        case "opencode": return "OpenCode"
        default: return agent
        }
    }

    public static func count(_ value: some BinaryInteger, _ singular: String, plural: String? = nil) -> String {
        "\(value) \(value == 1 ? singular : plural ?? singular + "s")"
    }

    public static func storageSize(_ files: [String: Int64]) -> String? {
        let db = files["db"] ?? 0
        let wal = files["wal"] ?? 0
        if db == 0 && wal == 0 {
            return nil
        }
        return bytes(Double(db + wal))
    }

    private static let toolInputKeys = ["command", "file_path", "path", "pattern", "query", "url", "description", "prompt"]

    public static func excerpt(_ text: String, matching query: String = "") -> String {
        guard let call = text.wholeMatch(of: /(?s)([A-Za-z][\w.:-]*) (\{.*)/) else { return text }
        var inputs: [String: String] = [:]
        for field in call.2.matches(of: /"([a-z_]+)"\s*:\s*"((?:[^"\\]|\\.)*)"/) {
            let key = String(field.1)
            if inputs[key] == nil, let value = try? JSONDecoder().decode(String.self, from: Data("\"\(field.2)\"".utf8)) {
                inputs[key] = value
            }
        }
        let terms = query.lowercased().split { !$0.isLetter && !$0.isNumber }.filter { !["and", "or", "not", "near"].contains($0) }
        let candidates = toolInputKeys.compactMap { inputs[$0] }.filter { !$0.isEmpty }
        let matching = terms.isEmpty ? candidates : candidates.filter { value in terms.contains { value.lowercased().contains($0) } }
        guard let value = matching.first else { return text }
        return "\(call.1): \(value.split(whereSeparator: \.isNewline).joined(separator: " "))"
    }

    public static func countdown(untilRFC3339 timestamp: String, now: Date = Date()) -> String? {
        let formatter = ISO8601DateFormatter()
        guard let target = formatter.date(from: timestamp) else { return nil }
        let remaining = Int(target.timeIntervalSince(now))
        if remaining <= 0 { return "Expired" }
        let mins = remaining / 60
        let secs = remaining % 60
        return String(format: "%d:%02d", mins, secs)
    }
}

public enum SetupCommand {
    public static let joinCodeVariable = "OHYA_JOIN_CODE"

    public static func arguments(binaryPath: String, bundleExecutableDir: String?, joinCodeVariable: String?, hub: Bool = false) -> [String] {
        let binaryDir = (binaryPath as NSString).deletingLastPathComponent
        let bundled = bundleExecutableDir.map { ($0 as NSString).standardizingPath == (binaryDir as NSString).standardizingPath } ?? false
        var arguments = [bundled ? "install" : "setup", "--json"]
        if hub {
            arguments.append("--hub")
        }
        if let joinCodeVariable {
            arguments += ["--join-code-env", joinCodeVariable]
        }
        return arguments
    }
}

public enum ReleaseVersion {
    public static func isNewer(_ candidate: String, than installed: String) -> Bool {
        guard let a = parse(candidate), let b = parse(installed) else { return false }
        if a.core != b.core {
            return a.core.lexicographicallyPrecedes(b.core) == false
        }
        return !a.prerelease && b.prerelease
    }

    private static func parse(_ version: String) -> (core: [Int], prerelease: Bool)? {
        guard version.hasPrefix("v") else { return nil }
        let body = version.dropFirst()
        let coreText = body.prefix { $0 != "-" && $0 != "+" }
        let parts = coreText.split(separator: ".", omittingEmptySubsequences: false).map { Int($0) }
        guard parts.count == 3, parts.allSatisfy({ $0 != nil }) else { return nil }
        return (parts.compactMap { $0 }, body.count > coreText.count && body[coreText.endIndex] == "-")
    }
}

public enum CopyFormatter {
    public static func finding(_ finding: StatusFinding) -> String {
        var lines = ["[\(finding.severity)] \(finding.code): \(finding.evidence)"]
        if let hint = finding.hint, !hint.isEmpty {
            lines.append(hint)
        }
        return lines.joined(separator: "\n")
    }

    public static func doctorFinding(_ finding: DoctorFinding) -> String {
        let label = finding.check.map { "\($0): " } ?? ""
        let detail = finding.detail ?? ""
        var lines = ["[\(finding.severity)] \(label)\(detail)".trimmingCharacters(in: .whitespaces)]
        if let remedy = finding.remedy, !remedy.isEmpty {
            lines.append("Remedy: \(remedy)")
        }
        return lines.joined(separator: "\n")
    }

    public static func setupReport(_ report: SetupReport) -> String {
        var lines = [report.isComplete ? "Setup complete" : "Setup incomplete"]
        for result in report.results {
            if let detail = result.detail, !detail.isEmpty {
                lines.append("- \(result.component): \(result.status) — \(detail)")
            } else {
                lines.append("- \(result.component): \(result.status)")
            }
        }
        return lines.joined(separator: "\n")
    }

    public static func logs(_ entries: [LogEntry]) -> String {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime]
        return entries.map { entry in
            let timestamp = formatter.string(from: Date(timeIntervalSince1970: Double(entry.timeMS) / 1000.0))
            let outcome = entry.outcome.map { " (\($0))" } ?? ""
            return "\(timestamp) \(entry.level.uppercased()) \(entry.component) \(entry.eventCode)\(outcome) [\(DisplayFormat.shortID(entry.instanceID))]"
        }.joined(separator: "\n")
    }

    public static func statusSummary(
        version: VersionData?,
        binaryPath: String?,
        setupNeeded: Bool,
        summary: StatusSummary,
        status: StatusData?,
        doctor: DoctorData?,
        lastError: OhyaRunnerError?,
        updateError: String?,
        actionError: String?
    ) -> String {
        var lines: [String] = []
        if let version {
            lines.append("ohya \(version.version) (schema \(version.schema))")
        } else {
            lines.append("ohya")
        }
        let stateLabel = setupNeeded ? "Not set up" : summary.iconState.shortStatusLabel
        lines.append("Status: \(summary.topologyLabel) · \(stateLabel)")
        if let binaryPath {
            lines.append("Binary: \(binaryPath)")
        }
        if let status {
            lines.append("State dir: \(status.topology.stateDir)")
            if !status.topology.agentRoots.isEmpty {
                let agents = status.topology.agentRoots.map { root -> String in
                    let name = DisplayFormat.agentDisplayName(root.agent)
                    let excluded = status.instances.reduce(0) { $0 + Int($1.excluded?[root.agent] ?? 0) }
                    if root.present == 0 {
                        return "\(name): not detected"
                    }
                    if excluded > 0 {
                        return "\(name): watching (\(excluded) excl)"
                    }
                    return "\(name): watching"
                }.joined(separator: ", ")
                lines.append("Agents: \(agents)")
            }
            if summary.activeSources > 0 || summary.stoppedSources > 0 {
                var parts = ["\(summary.activeSources) active"]
                if summary.stoppedSources > 0 {
                    parts.append("\(summary.stoppedSources) stopped")
                }
                lines.append("Sources: \(parts.joined(separator: ", "))")
            }
            if summary.totalBacklogBytes > 0 {
                lines.append("Backlog: \(DisplayFormat.bytes(summary.totalBacklogBytes)) remaining")
            }
            lines.append("Storage: \(storageDescription(status: status))")
            if let remoteHub = status.remoteHub, remoteHub.reachable, let hub = remoteHub.hub {
                lines.append("Hub: \(hub.version) (\(remoteHub.transportPath ?? "connected"))")
            }
        }
        if let transport = doctor?.transport {
            var parts = [transport.path]
            if let answers = transport.hubAnswers {
                parts.insert(answers ? "hub reachable" : "hub unreachable", at: 0)
            }
            if let region = transport.relayRegion, !region.isEmpty {
                parts.append("relay \(region)")
            }
            if let rtt = transport.roundTripMS {
                parts.append(String(format: "%.0f ms", rtt))
            }
            lines.append("Transport: \(parts.joined(separator: ", "))")
        }
        if let lastError {
            lines.append("Error:\n\(lastError.copyableText)")
        }
        if let updateError, !updateError.isEmpty {
            lines.append("Update error: \(updateError)")
        }
        if let actionError, !actionError.isEmpty {
            lines.append("Action error: \(actionError)")
        }
        if !summary.actionableWarnings.isEmpty {
            lines.append("Findings:")
            for item in summary.actionableWarnings {
                lines.append("- \(finding(item).replacingOccurrences(of: "\n", with: "\n  "))")
            }
        }
        if let doctor {
            let issues = doctor.findings.filter { $0.severity != "ok" }
            if issues.isEmpty {
                lines.append("Doctor: all checks ok")
            } else {
                lines.append("Doctor:")
                for item in issues {
                    lines.append("- \(doctorFinding(item).replacingOccurrences(of: "\n", with: "\n  "))")
                }
            }
        }
        return lines.joined(separator: "\n")
    }

    private static func storageDescription(status: StatusData) -> String {
        if status.storage.location == "remote-hub" {
            if let remote = status.remoteHub, remote.reachable, remote.supported,
               let files = remote.storageFiles, let size = DisplayFormat.storageSize(files) {
                return "\(size) (hub)"
            }
            return "owned by hub"
        }
        return DisplayFormat.storageSize(status.storage.files ?? [:]) ?? "empty"
    }
}
