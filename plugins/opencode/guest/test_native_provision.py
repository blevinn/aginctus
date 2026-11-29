import unittest

from provision import native_payload


class NativeProvisionTests(unittest.TestCase):
    def test_native_endpoint_requires_private_fixed_port(self):
        import json
        payload = {"endpoint": "http://10.1.2.3:4000/v1", "model": "model", "key": "sk-synthetic"}
        self.assertEqual(str(native_payload(json.dumps(payload))[1]), "10.1.2.3")
        for endpoint in ("http://example.org:4000/v1", "http://127.0.0.1:4000/v1", "http://10.1.2.3:8080/v1", "http://8.8.8.8:4000/v1"):
            with self.subTest(endpoint=endpoint), self.assertRaises(ValueError):
                native_payload(json.dumps(dict(payload, endpoint=endpoint)))


if __name__ == "__main__":
    unittest.main()
