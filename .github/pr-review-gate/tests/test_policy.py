import copy
import unittest

from pr_review_gate.policy import evaluate_roles


HEAD = "a" * 40
BASE = "b" * 40
DIGEST = "sha256:" + "c" * 64


def result(role, recommendation="no_concerns_found", risk="low", issues=None, concerns=None):
    return {
        "schema_version": 1,
        "role": role,
        "head_sha": HEAD,
        "base_sha": BASE,
        "input_digest": DIGEST,
        "coverage": {"complete": True, "reasons": []},
        "status": "complete",
        "review": {
            "merge_recommendation": recommendation,
            "risk_level": risk,
            "key_issues_to_review": [] if issues is None else issues,
            "security_concerns": [] if concerns is None else concerns,
        },
    }


def valid_roles():
    return {role: result(role) for role in ("correctness", "security", "quality")}


ISSUE = {"title": "Out of bounds", "body": "Index may exceed length", "file": "app.py", "line": 12}


class PolicyTests(unittest.TestCase):
    def decision(self, roles, profile="strict"):
        return evaluate_roles(roles, profile, HEAD, BASE)[0]

    def test_clean_profiles(self):
        expected = {"observe": "OBSERVE", "strict": "APPROVE", "balanced": "APPROVE", "permissive": "APPROVE"}
        for profile, decision in expected.items():
            with self.subTest(profile=profile):
                self.assertEqual(self.decision(valid_roles(), profile), decision)

    def test_concrete_required_change(self):
        roles = valid_roles()
        roles["correctness"]["review"].update(merge_recommendation="changes_required", key_issues_to_review=[ISSUE])
        self.assertEqual(self.decision(roles), "REQUEST_CHANGES")
        self.assertEqual(self.decision(roles, "observe"), "OBSERVE")

    def test_observe_preserves_blocking_security_verdict(self):
        roles = valid_roles()
        roles["security"]["review"].update(
            merge_recommendation="changes_required",
            risk_level="high",
            key_issues_to_review=[ISSUE],
        )
        decision, summary, _ = evaluate_roles(roles, "observe", HEAD, BASE)
        self.assertEqual(decision, "OBSERVE")
        self.assertIn("Proposed REQUEST_CHANGES", summary)
        self.assertIn("security", summary)

    def test_observe_preserves_high_risk_manual_verdict(self):
        roles = valid_roles()
        roles["security"]["review"]["risk_level"] = "high"
        decision, summary, _ = evaluate_roles(roles, "observe", HEAD, BASE)
        self.assertEqual(decision, "OBSERVE")
        self.assertIn("Proposed MANUAL", summary)
        self.assertIn("High-risk", summary)

    def test_observe_preserves_clean_approval_verdict(self):
        decision, summary, _ = evaluate_roles(valid_roles(), "observe", HEAD, BASE)
        self.assertEqual(decision, "OBSERVE")
        self.assertIn("Proposed APPROVE", summary)

    def test_unlocated_required_change_is_not_published(self):
        roles = valid_roles()
        roles["correctness"]["review"].update(merge_recommendation="changes_required", key_issues_to_review=[])
        self.assertEqual(self.decision(roles), "MANUAL")
        roles["correctness"]["review"]["key_issues_to_review"] = [{"title": "Bug", "body": "Details", "file": "app.py", "line": 0}]
        self.assertEqual(self.decision(roles), "MANUAL")

    def test_profile_boundaries(self):
        roles = valid_roles()
        roles["quality"]["review"]["risk_level"] = "medium"
        self.assertEqual(self.decision(roles, "strict"), "MANUAL")
        self.assertEqual(self.decision(roles, "balanced"), "APPROVE")
        roles["quality"]["review"]["merge_recommendation"] = "needs_review"
        self.assertEqual(self.decision(roles, "balanced"), "MANUAL")
        self.assertEqual(self.decision(roles, "permissive"), "APPROVE")

    def test_security_and_high_risk_never_approve(self):
        roles = valid_roles()
        roles["security"]["review"]["merge_recommendation"] = "needs_review"
        self.assertEqual(self.decision(roles, "permissive"), "MANUAL")
        roles = valid_roles()
        roles["security"]["review"]["security_concerns"] = ["Potential secret leak"]
        self.assertEqual(self.decision(roles, "permissive"), "MANUAL")
        roles = valid_roles()
        roles["quality"]["review"]["risk_level"] = "high"
        self.assertEqual(self.decision(roles, "permissive"), "MANUAL")

    def test_fail_closed_for_invalid_or_partial_results(self):
        mutations = [
            lambda r: r.pop("quality"),
            lambda r: r["quality"].update(status="error"),
            lambda r: r["quality"].update(schema_version=2),
            lambda r: r["quality"].update(head_sha="d" * 40),
            lambda r: r["quality"].update(input_digest="different"),
            lambda r: r["quality"]["coverage"].update(complete=False),
            lambda r: r["quality"]["coverage"].update(reasons=["truncated"]),
            lambda r: r["quality"]["review"].update(risk_level="unknown"),
            lambda r: r["quality"]["review"].pop("security_concerns"),
        ]
        for mutate in mutations:
            with self.subTest(mutation=mutate):
                roles = copy.deepcopy(valid_roles())
                mutate(roles)
                self.assertEqual(self.decision(roles, "permissive"), "MANUAL")

    def test_unknown_profile_rejected(self):
        with self.assertRaises(ValueError):
            self.decision(valid_roles(), "unknown")


if __name__ == "__main__":
    unittest.main()
