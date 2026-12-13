import Foundation
import OhyaMenuBarCore
import XCTest

final class RunnerCancellationTests: XCTestCase {
    func testCancellingTheTaskTerminatesTheRunningProcess() async throws {
        let dir = try temporaryDirectory()
        let pidFile = dir.appendingPathComponent("pid").path
        let runner = OhyaRunner()
        let task = Task {
            try await runner.runRaw(
                binaryPath: "/bin/sh",
                arguments: ["-c", "echo $$ > \"$0\"; exec sleep 30", pidFile]
            )
        }
        let pid = try await waitForPID(at: pidFile)
        let started = ContinuousClock.now
        task.cancel()

        do {
            _ = try await task.value
            XCTFail("a cancelled run returned a result")
        } catch is CancellationError {
        }
        XCTAssertLessThan(started.duration(to: .now), .seconds(5))
        XCTAssertNotEqual(kill(pid, 0), 0, "the child is still running: the runner returned before it reaped the child")
    }

    func testACancelledTaskDoesNotLaunchTheProcess() async throws {
        let dir = try temporaryDirectory()
        let marker = dir.appendingPathComponent("launched").path
        let runner = OhyaRunner()
        let task = Task {
            withUnsafeCurrentTask { $0?.cancel() }
            return try await runner.runRaw(binaryPath: "/usr/bin/touch", arguments: [marker])
        }

        do {
            _ = try await task.value
            XCTFail("a cancelled run returned a result")
        } catch is CancellationError {
        }
        XCTAssertFalse(FileManager.default.fileExists(atPath: marker))
    }

    private func temporaryDirectory() throws -> URL {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        return dir
    }

    private func waitForPID(at path: String) async throws -> pid_t {
        for _ in 0..<200 {
            if let text = try? String(contentsOfFile: path, encoding: .utf8),
               let pid = pid_t(text.trimmingCharacters(in: .whitespacesAndNewlines)) {
                return pid
            }
            try await Task.sleep(for: .milliseconds(10))
        }
        XCTFail("the child process did not start within 2 s")
        throw CancellationError()
    }
}
