"""Preflight rejections that need no container engine (the Compose-config checks run in scripts\\e2e.ps1)."""

import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "scripts"))
import compose_preflight  # noqa: E402


class PreflightEnvironmentRules(unittest.TestCase):
    def problems(self, backend: str, env: dict[str, str]) -> list[str]:
        return compose_preflight.check(backend, ["up"], env)

    def test_both_profiles_selected_is_rejected(self) -> None:
        found = self.problems("python", {"COMPOSE_PROFILES": "python,go"})
        self.assertEqual(len(found), 1)
        self.assertIn("both python and go", found[0])

    def test_other_profile_in_environment_is_rejected(self) -> None:
        found = self.problems("go", {"COMPOSE_PROFILES": "python"})
        self.assertIn("'python' but 'go' was requested", found[0])

    def test_backend_variable_must_agree_with_the_request(self) -> None:
        found = self.problems("python", {"SITEWATCH_BACKEND": "go"})
        self.assertIn("disagrees", found[0])

    def test_live_mode_is_never_started_from_compose(self) -> None:
        found = self.problems("python", {"SITEWATCH_PLANET_MODE": "live", "CI": "true"})
        self.assertTrue(any("fake mode only" in p for p in found))
        self.assertTrue(any("never be selected in CI" in p for p in found))

    def test_usage_error_without_a_backend(self) -> None:
        self.assertEqual(compose_preflight.main([]), 2)
        self.assertEqual(compose_preflight.main(["both"]), 2)


if __name__ == "__main__":
    unittest.main()
