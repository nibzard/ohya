#!/usr/bin/env python3
"""Test demo/build.py without a recording and without its video tools. Usage: python3 -m unittest demo.test_build"""
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import build  # noqa: E402


def cast(*marks):
    lines = [json.dumps({"version": 2, "width": 100, "height": 30})]
    lines += [json.dumps([at, "o", text]) for at, text in marks]
    return "\n".join(lines) + "\n"


CLAUDE = cast((0.5, "esc to interrupt"), (2.0, "· done"))
CODEX = cast((0.5, "Ask Codex"), (1.0, "Working\r\n\r\n\r\n  Called ohya.sql (sql tool)\r\n"), (2.0, "Worked for 1m"))


def plain_screen(events, tmp):
    return "".join(data for _, _, data in events).splitlines()


class TempCase(unittest.TestCase):
    def setUp(self):
        self.root = Path(tempfile.mkdtemp(prefix="ohya-build-test-"))
        self.addCleanup(shutil.rmtree, self.root, ignore_errors=True)


class ScenesTest(TempCase):
    def setUp(self):
        super().setUp()
        (self.root / "claude.cast").write_text(CLAUDE)
        (self.root / "codex.cast").write_text(CODEX)

    def test_scenes_find_the_row_of_the_zoom_target(self):
        with mock.patch.object(build, "screen_lines", plain_screen):
            parts = build.scenes(self.root)
        self.assertEqual([len(part[1][0]) for part in parts if part[0] == "scene"], [2, 3])
        self.assertEqual([part[3] for part in parts if part[0] == "scene"], [None, 3])

    def test_scenes_read_the_zoom_row_from_a_real_screen(self):
        if not shutil.which("tmux"):
            self.skipTest("tmux is not on PATH")
        parts = build.scenes(self.root)
        self.assertEqual(parts[4][3], 3)
        build.build_cast(parts, self.root / "final.cast")
        self.assertEqual(json.loads((self.root / "final.cast").read_text().splitlines()[0])["version"], 2)

    def test_a_missing_zoom_target_stops_the_build_before_the_outputs(self):
        final = self.root / "final.cast"
        final.write_text("old cast\n")
        with mock.patch.object(build, "screen_lines", return_value=["Ask Codex"] * 30), \
                mock.patch.object(build, "build_video") as make_video:
            with self.assertRaises(SystemExit) as stopped:
                build.main(self.root, self.root)
        self.assertEqual(str(stopped.exception),
                         "the zoom target is not on the last screen of the Codex scene")
        self.assertEqual(final.read_text(), "old cast\n")
        make_video.assert_not_called()


class VideoTest(TempCase):
    def test_the_video_zooms_on_the_row_that_the_scene_found(self):
        for row in (0, 4):
            with self.subTest(row=row):
                scene = ("scene", ([[0.0, "o", "hello"]], 4.0), 4.0, row)
                with mock.patch.object(build, "write_cast"), \
                        mock.patch.object(build, "screen_lines", return_value=[""] * 30) as read_screen, \
                        mock.patch.object(build, "last_frame", return_value=mock.Mock()), \
                        mock.patch.object(build, "zoom_frames", side_effect=RuntimeError) as zoom, \
                        mock.patch.object(build.subprocess, "run"):
                    with self.assertRaises(RuntimeError):
                        build.build_video([scene], self.root)
                self.assertEqual(zoom.call_args.args[1], row)
                read_screen.assert_not_called()

    def test_a_scene_without_a_zoom_target_gets_no_frames(self):
        scene = ("scene", ([[0.0, "o", "hello"]], 4.0), 4.0, None)
        with mock.patch.object(build, "write_cast"), \
                mock.patch.object(build, "zoom_frames") as zoom, \
                mock.patch.object(build, "Image"), \
                mock.patch.object(build.subprocess, "run"):
            build.build_video([scene], self.root)
        zoom.assert_not_called()


class CastTest(TempCase):
    def test_the_cast_holds_the_zoom_time_of_a_scene_with_a_zoom_row(self):
        scenes = [("scene", ([[0.0, "o", "a"]], 4.0), 2.0, 0), ("scene", ([[0.0, "o", "b"]], 1.0), 2.0, None)]
        build.build_cast(scenes, self.root / "final.cast")
        last = (self.root / "final.cast").read_text().splitlines()[-1]
        self.assertEqual(json.loads(last)[0], 4.0 + 2.0 + sum(build.ZOOM_SECONDS) + 1.0 + 2.0)


class ScreenLinesTest(TempCase):
    def test_the_server_stops_when_a_tmux_command_fails(self):
        commands = []

        def fake(args, **options):
            commands.append(args)
            if "resize-window" in args:
                raise subprocess.CalledProcessError(1, args)
            return subprocess.CompletedProcess(args, 0, stdout="", stderr="")

        with mock.patch.object(build.subprocess, "run", fake), mock.patch.object(build.time, "sleep"):
            with self.assertRaises(subprocess.CalledProcessError):
                build.screen_lines([(0.0, "o", "hello")], self.root)
        self.assertEqual(commands[-1][-1], "kill-server")
        self.assertEqual(len({args[args.index("-L") + 1] for args in commands}), 1)


if __name__ == "__main__":
    unittest.main()
