import unittest
from unittest.mock import patch

import litellm_admin as admin


class AdminTests(unittest.TestCase):
    @patch.object(admin, "master_key", return_value="master-key")
    @patch.object(admin, "models", return_value={"existing"})
    @patch.object(admin, "require")
    def test_register_refuses_existing_alias(self, request, _models, _master):
        with self.assertRaises(ValueError):
            admin.execute("register-model", {"model":"existing","source":"openai/test","key":"synthetic-credential"})
        request.assert_not_called()

    @patch.object(admin, "master_key", return_value="master-key")
    @patch.object(admin, "models", return_value={"model"})
    @patch.object(admin, "require", return_value={"key":"sk-synthetic-key-value","models":["other"]})
    def test_preserves_key_on_invalid_scope(self, _request, _models, _master):
        result = admin.execute("issue-key", {"model":"model","keyAlias":"exact-alias"})
        self.assertFalse(result["verified"])
        self.assertEqual(result["key"], "sk-synthetic-key-value")

    @patch.object(admin, "master_key", return_value="master-key")
    @patch.object(admin, "require", return_value={"deleted_keys":["hash"]})
    @patch.object(admin, "request", return_value=(403, None))
    def test_revoke_checks_denial(self, _request, _require, _master):
        self.assertTrue(admin.execute("revoke-key", {"model":"model","key":"sk-synthetic-key-value"})["verified"])


if __name__ == "__main__":
    unittest.main()
