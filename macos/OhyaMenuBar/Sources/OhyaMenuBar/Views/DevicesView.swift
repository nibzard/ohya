import AppKit
import OhyaMenuBarCore
import SwiftUI

struct DevicesView: View {
    let model: AppModel
    @State private var revokingDevice: PairedDevice?
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 12) {
                if let status = model.status {
                    currentDeviceSection(status.topology)
                }
                if model.summary.isRemote {
                    joinedDeviceCard
                    invitationContent
                } else {
                    hubDevicesContent
                }
            }
            .padding(14)
        }
        .task(id: model.isPopoverVisible ? model.activeInvite?.id : nil) {
            await model.watchInviteStatus()
        }
        .confirmationDialog(
            "Revoke device \(revokingDevice.map { DisplayFormat.shortID($0.id) } ?? "")?",
            isPresented: Binding(
                get: { revokingDevice != nil },
                set: { if !$0 { revokingDevice = nil } }
            ),
            titleVisibility: .visible
        ) {
            Button("Revoke Permanently", role: .destructive) {
                if let target = revokingDevice {
                    Task { await model.revokeDevice(target.id) }
                }
                revokingDevice = nil
            }
            Button("Cancel", role: .cancel) {
                revokingDevice = nil
            }
        } message: {
            Text("Revocation is final for this device identity. Its connections close immediately and re-admission requires a new device identity.")
        }
    }

    private func currentDeviceSection(_ topology: StatusTopology) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text("This Device")
                .font(.caption.weight(.semibold))
                .foregroundStyle(.secondary)

            Label {
                deviceIdentity(topology.deviceID, detail: model.summary.topologyLabel)
            } icon: {
                Image(systemName: "desktopcomputer")
            }
            .padding(.vertical, 6)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .contextMenu {
            if let deviceID = topology.deviceID {
                copyDeviceIDButton(deviceID)
            }
        }
    }

    private var joinedDeviceCard: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack {
                Label("Remote Hub", systemImage: "network")
                    .font(.subheadline.weight(.medium))
                Spacer()
                inviteButton
            }

            if let hubID = model.status?.remoteHub?.hub?.deviceID {
                row("Device ID", value: DisplayFormat.shortID(hubID))
                    .contextMenu { copyDeviceIDButton(hubID) }
            }

            if let transport = model.doctor?.transport {
                VStack(spacing: 5) {
                    row(
                        "Hub reachable",
                        value: transport.hubAnswers.map { $0 ? "Yes" : "No" } ?? "Checking",
                        dot: hubReachability(transport.hubAnswers)
                    )
                    row("Path", value: transport.path.capitalized)
                    if let region = transport.relayRegion, !region.isEmpty {
                        row("Relay", value: region)
                    }
                    if let rtt = transport.roundTripMS {
                        row("Round trip", value: String(format: "%.0f ms", rtt))
                    }
                }
            } else {
                Text("Sessions upload automatically over the encrypted Tailcat tailnet.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
        }
        .textSelection(.enabled)
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(10)
        .ohyaGlassControl(cornerRadius: 10)
    }

    @ViewBuilder
    private var hubDevicesContent: some View {
        if model.status != nil && (!model.summary.isHub || model.hubSetupReport != nil || model.hubSetupError != nil) {
            hubSetupCard
        } else {
            pairedDevicesContent
        }
    }

    private var hubSetupCard: some View {
        VStack(alignment: .leading, spacing: 8) {
            Label("Share memory with other devices", systemImage: "point.3.connected.trianglepath.dotted")
                .font(.subheadline.weight(.medium))
            Text("Make this Mac a hub so your other machines can join over the encrypted Tailcat tailnet and share one memory.")
                .font(.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            Button {
                Task { await model.setUpHub() }
            } label: {
                Label(model.isSettingUpHub ? "Setting Up Hub…" : "Make This Mac a Hub", systemImage: "antenna.radiowaves.left.and.right")
                    .font(.caption.weight(.medium))
            }
            .buttonStyle(.borderedProminent)
            .controlSize(.small)
            .disabled(model.resolvedBinaryPath == nil || model.isSettingUpHub)

            if let report = model.hubSetupReport {
                SetupReportCard(model: model, report: report, isRetrying: model.isSettingUpHub) {
                    Task { await model.setUpHub() }
                }
            }

            if let err = model.hubSetupError {
                errorRow(err)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(10)
        .ohyaGlassControl(cornerRadius: 10)
    }

    @ViewBuilder
    private var pairedDevicesContent: some View {
        HStack {
            Text("Paired Devices")
                .font(.caption.weight(.semibold))
                .foregroundStyle(.secondary)
            Spacer()
            inviteButton
        }

        invitationContent

        if model.isLoadingDevices && model.devicesData == nil {
            ProgressView()
                .controlSize(.small)
                .frame(maxWidth: .infinity)
                .padding(.vertical, 16)
        } else if let devices = model.devicesData?.devices, !devices.isEmpty {
            VStack(spacing: 0) {
                ForEach(Array(devices.enumerated()), id: \.element.id) { index, device in
                    deviceRow(device)
                    if index < devices.count - 1 {
                        Divider().opacity(0.35)
                    }
                }
            }
        } else {
            Text("No remote devices paired yet. Click Invite Device to add one.")
                .font(.caption)
                .foregroundStyle(.secondary)
                .padding(.vertical, 12)
        }
    }

    private var inviteButton: some View {
        Button {
            Task { await model.createDeviceInvite() }
        } label: {
            Label(model.isCreatingInvite ? "Creating Invite…" : "Invite Device", systemImage: "plus")
                .font(.caption.weight(.medium))
        }
        .buttonStyle(.bordered)
        .controlSize(.small)
        .disabled(model.resolvedBinaryPath == nil || model.status == nil || model.isCreatingInvite)
    }

    @ViewBuilder
    private var invitationContent: some View {
        if let invite = model.activeInvite {
            inviteCard(invite)
        }

        if let err = model.devicesError {
            errorRow(err)
        }
    }

    private func errorRow(_ err: String) -> some View {
        HStack(alignment: .top, spacing: 6) {
            Text(err)
                .font(.caption)
                .foregroundStyle(.orange)
                .fixedSize(horizontal: false, vertical: true)
                .textSelection(.enabled)
            Spacer(minLength: 4)
            CopyFeedbackButton("Copy") {
                model.copyText(err)
            }
        }
    }

    private func inviteCard(_ invite: DeviceInviteData) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            TimelineView(.periodic(from: .now, by: 1)) { context in
                let remaining = DisplayFormat.countdown(untilRFC3339: invite.expiresAt, now: context.date)
                let joined = model.inviteStatus?.state == .used
                let expired = model.inviteStatus?.state == .expired || remaining == "Expired"

                HStack {
                    Label("One-time invitation", systemImage: "key.fill")
                        .font(.caption.weight(.semibold))
                        .foregroundStyle(OhyaTheme.brandPurple)
                    Spacer()
                    if joined {
                        Label("Joined", systemImage: "checkmark.circle.fill")
                            .font(.caption.weight(.medium))
                    } else if let remaining {
                        Text(expired ? "Expired" : remaining)
                            .font(.caption.monospacedDigit().weight(.medium))
                            .foregroundStyle(expired ? .red : .secondary)
                            .contentTransition(reduceMotion ? .identity : .numericText())
                    }
                }

                if joined, let deviceID = model.inviteStatus?.usedBy {
                    Text("Device \(DisplayFormat.shortID(deviceID)) joined the hub.")
                        .font(.caption2)
                        .foregroundStyle(.secondary)
                } else if !joined && !expired {
                    Text("The join code clears from your clipboard after 60 seconds.")
                        .font(.caption2)
                        .foregroundStyle(.secondary)

                    HStack(spacing: 8) {
                        CopyFeedbackButton("Copy Code", copiedLabel: "Copied", systemImage: "lock.doc") {
                            model.copyInviteCode()
                        }
                        CopyFeedbackButton("Copy Install Cmd", copiedLabel: "Copied", systemImage: "terminal") {
                            model.copyJoinCommand()
                        }
                        Spacer()
                    }
                }
            }

            if model.inviteStatusCheckFailed {
                Text("Could not check whether the device joined.")
                    .font(.caption2)
                    .foregroundStyle(.secondary)
            }
        }
        .padding(10)
        .ohyaGlassControl(cornerRadius: 10)
    }

    private func deviceRow(_ device: PairedDevice) -> some View {
        HStack(spacing: 8) {
            StatusDot(device.state == "paired" ? .good : .inactive)
            deviceIdentity(device.id, detail: [device.state, device.lastPath]
                .compactMap { $0 }
                .filter { !$0.isEmpty }
                .joined(separator: " · "))
            Spacer()
            if device.state == "paired" {
                Button("Revoke") {
                    NSApp.activate(ignoringOtherApps: true)
                    revokingDevice = device
                }
                .buttonStyle(.borderless)
                .font(.caption)
                .foregroundStyle(.red)
            }
        }
        .padding(.vertical, 6)
        .contextMenu { copyDeviceIDButton(device.id) }
    }

    private func deviceIdentity(_ id: String?, detail: String) -> some View {
        VStack(alignment: .leading, spacing: 2) {
            if let id {
                Text(DisplayFormat.shortID(id))
                    .font(.subheadline.monospaced())
            } else {
                Text("This Mac")
                    .font(.subheadline)
            }
            Text(detail)
                .font(.caption2)
                .foregroundStyle(.secondary)
        }
        .textSelection(.enabled)
    }

    private func copyDeviceIDButton(_ id: String) -> some View {
        Button("Copy Device ID") {
            model.copyText(id, notice: "Device ID copied")
        }
    }

    private func hubReachability(_ hubAnswers: Bool?) -> StatusDot.Health {
        switch hubAnswers {
        case true?:
            return .good
        case false?:
            return .failing
        case nil:
            return .inactive
        }
    }

    private func row(_ label: String, value: String, dot: StatusDot.Health? = nil) -> some View {
        HStack {
            Text(label)
                .font(.caption)
                .foregroundStyle(.secondary)
            Spacer()
            if let dot {
                StatusDot(dot)
            }
            Text(value)
                .font(.caption.monospacedDigit())
        }
    }
}
