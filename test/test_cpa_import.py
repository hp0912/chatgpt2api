import json
import os
import tempfile
import unittest
from pathlib import Path
from datetime import datetime, timedelta, timezone
from unittest.mock import Mock, patch

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from services.config import config
from services.openai_backend_api import InvalidAccessTokenError
from services.account_service import AccountService
from services.cpa_service import CPAConfig, CPAImportService, fetch_remote_account
from services.storage.json_storage import JSONStorageBackend


class CPAImportTests(unittest.TestCase):
    def setUp(self):
        self.temp_dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp_dir.cleanup)
        self.root = Path(self.temp_dir.name)
        self.config = CPAConfig(self.root / "cpa.json")
        self.pool = self.config.add_pool("test", "https://cpa.example", "test-key")
        self.importer = CPAImportService(self.config)
        self.storage = JSONStorageBackend(self.root / "accounts.json")
        self.accounts = AccountService(self.storage)
        self.config.set_import_job(self.pool["id"], {"status": "pending", "total": 1})

        for target, value in (
            ("services.cpa_service.account_service", self.accounts),
            ("services.cpa_service.cpa_config", self.config),
            ("services.account_service.log_service.add", Mock()),
            ("services.account_service.AccountService._save_cumulative_total", Mock()),
        ):
            patcher = patch(target, value)
            patcher.start()
            self.addCleanup(patcher.stop)
        self.session = Mock()
        self.session.get.return_value.ok = True
        patcher = patch("services.cpa_service.Session", return_value=self.session)
        patcher.start()
        self.addCleanup(patcher.stop)

    def test_remote_download_preserves_tokens_without_importing_unrelated_state(self):
        self.session.get.return_value.json.return_value = {
            "access_token": " access-test ",
            "refresh_token": " refresh-test ",
            "id_token": " id-test ",
            "disabled": True,
            "status": "禁用",
        }

        account, error = fetch_remote_account(self.pool, "account.json")

        self.assertIsNone(error)
        self.assertIsNotNone(account.pop("last_cpa_sync_at"))
        self.assertEqual(account, {
            "access_token": "access-test",
            "refresh_token": "refresh-test",
            "id_token": "id-test",
            "source_type": "codex",
            "cpa_pool_id": self.pool["id"],
            "cpa_file_name": "account.json",
        })
        self.session.get.assert_called_once_with(
            "https://cpa.example/v0/management/auth-files/download",
            headers={"Authorization": "Bearer test-key", "Accept": "application/json"},
            params={"name": "account.json"}, timeout=30,
        )
        self.session.close.assert_called_once()

    def test_remote_import_persists_source_and_syncs_rotated_credentials_without_oauth(self):
        self.session.get.return_value.json.return_value = {
            "access_token": "access-test", "refresh_token": "refresh-test", "id_token": "id-test",
        }
        with patch.object(self.accounts, "refresh_accounts", return_value={"refreshed": 1}) as refresh:
            self.importer._run_import(self.pool["id"], self.pool, ["account.json"])
        refresh.assert_called_once_with(["access-test"])

        reloaded = AccountService(self.storage)
        account = reloaded.get_account("access-test")
        self.assertEqual(account["refresh_token"], "refresh-test")
        self.assertEqual(account["id_token"], "id-test")
        self.assertEqual(account["source_type"], "codex")
        job = self.config.get_import_job(self.pool["id"])
        self.assertEqual((job["status"], job["added"], job["refreshed"], job["failed"]),
                         ("completed", 1, 1, 0))
        self.assertNotIn("refresh-test", json.dumps(job))
        self.assertNotIn("id-test", json.dumps(job))

        self.session.get.return_value.json.return_value = {
            "access_token": "access-new", "refresh_token": "refresh-new", "id_token": "id-new",
        }
        with patch.object(reloaded, "_request_access_token_refresh") as oauth_refresh:
            self.assertEqual(reloaded.refresh_access_token("access-test", force=True), "access-new")
        oauth_refresh.assert_not_called()
        saved = AccountService(self.storage).get_account("access-new")
        self.assertEqual(saved["refresh_token"], "refresh-new")
        self.assertEqual(saved["id_token"], "id-new")
        self.assertEqual(saved["cpa_pool_id"], self.pool["id"])
        self.assertEqual(saved["cpa_file_name"], "account.json")
        self.assertIsNotNone(saved["last_cpa_sync_at"])
        self.assertIsNone(saved["last_token_refresh_at"])

    def test_reimport_supplements_credentials_and_access_only_files_do_not_erase_them(self):
        with patch.object(self.accounts, "refresh_accounts", return_value={"refreshed": 0}):
            for payload in (
                {"access_token": "access-test"},
                {"access_token": "access-test", "refresh_token": "refresh-test", "id_token": "id-test"},
                {"access_token": "access-test", "refresh_token": "  ", "id_token": None},
            ):
                self.session.get.return_value.json.return_value = payload
                self.importer._run_import(self.pool["id"], self.pool, ["account.json"])
        saved = AccountService(self.storage).get_account("access-test")
        self.assertEqual(saved["refresh_token"], "refresh-test")
        self.assertEqual(saved["id_token"], "id-test")
        self.assertEqual(len(self.storage.load_accounts()), 1)
        job = self.config.get_import_job(self.pool["id"])
        self.assertEqual((job["added"], job["skipped"]), (0, 1))

    def test_invalid_download_is_reported_without_saving_credentials(self):
        for payload, expected_error in (([], "invalid payload"),
                                        ({"refresh_token": "secret-refresh"}, "missing access_token")):
            with self.subTest(payload=payload):
                self.config.set_import_job(self.pool["id"], {"status": "pending", "total": 1})
                self.session.get.return_value.json.return_value = payload
                with patch.object(self.accounts, "refresh_accounts") as refresh:
                    self.importer._run_import(self.pool["id"], self.pool, ["account.json"])
                refresh.assert_not_called()
                self.assertEqual(self.storage.load_accounts(), [])
                job = self.config.get_import_job(self.pool["id"])
                self.assertEqual((job["status"], job["failed"]), ("failed", 1))
                self.assertEqual(job["errors"], [{"name": "account.json", "error": expected_error}])
                self.assertNotIn("secret-refresh", json.dumps(job))

    def import_account(self, token="access-test"):
        self.session.get.return_value.json.return_value = {
            "access_token": token, "refresh_token": "refresh-test", "id_token": "id-test",
        }
        with patch.object(self.accounts, "refresh_accounts", return_value={"refreshed": 0}):
            self.importer._run_import(self.pool["id"], self.pool, ["account.json"])

    def test_periodic_sync_includes_abnormal_accounts_without_refresh_token(self):
        self.import_account()
        self.accounts.update_account("access-test", {
            "status": "异常", "refresh_token": "",
            "last_cpa_sync_at": (datetime.now(timezone.utc) - timedelta(days=4)).isoformat(),
        })
        self.assertEqual(self.accounts.list_cpa_tokens(), ["access-test"])
        self.assertEqual(self.accounts.list_expiring_access_tokens(), [])
        self.assertEqual(self.accounts.list_refresh_token_keepalive_tokens(), [])
        self.session.get.return_value.json.return_value = {"access_token": "access-new"}
        with patch.object(self.accounts, "_request_access_token_refresh") as oauth:
            self.assertEqual(self.accounts.refresh_access_token("access-test"), "access-new")
        oauth.assert_not_called()
        self.session.get.reset_mock()
        self.accounts.refresh_access_token("access-new")
        self.session.get.assert_not_called()

    def test_sync_failure_or_missing_source_never_falls_back_to_oauth(self):
        for problem in ("http", "missing_pool", "missing_file"):
            with self.subTest(problem=problem):
                self.import_account()
                with patch.object(self.accounts, "_request_access_token_refresh") as oauth:
                    if problem == "http":
                        self.session.get.return_value.ok = False
                        self.session.get.return_value.status_code = 503
                    elif problem == "missing_pool":
                        self.accounts.update_account("access-test", {"cpa_pool_id": "missing"})
                    else:
                        self.accounts.update_account("access-test", {"cpa_file_name": ""})
                    self.assertEqual(self.accounts.refresh_access_token("access-test", force=True), "access-test")
                    oauth.assert_not_called()
                account = self.accounts.get_account("access-test")
                self.assertIn("CPA sync failed", account["last_token_refresh_error"])
                self.assertEqual(account["refresh_token"], "refresh-test")
                self.session.get.return_value.ok = True

    def test_reimport_rotation_preserves_account_and_active_image_slots(self):
        self.import_account()
        self.accounts.update_account("access-test", {"success": 7, "quota": 2})
        self.accounts._image_inflight["access-test"] = 1
        self.import_account("access-new")
        self.assertEqual(len(self.storage.load_accounts()), 1)
        account = self.accounts.get_account("access-test")
        self.assertEqual(account["access_token"], "access-new")
        self.assertEqual(account["success"], 7)
        self.assertEqual(self.accounts._image_inflight["access-new"], 1)
        self.accounts.release_image_slot("access-test")
        self.assertNotIn("access-new", self.accounts._image_inflight)
        self.assertEqual(self.config.get_import_job(self.pool["id"])["skipped"], 1)

    def test_invalid_token_forces_cpa_sync_then_retries_user_info(self):
        self.import_account()
        self.session.get.return_value.json.return_value = {"access_token": "access-new"}
        old_backend, new_backend = Mock(), Mock()
        old_backend.get_user_info.side_effect = InvalidAccessTokenError("expired")
        new_backend.get_user_info.return_value = {"status": "正常", "quota": 2}
        with (
            patch("services.openai_backend_api.OpenAIBackendAPI", side_effect=[old_backend, new_backend]) as backend,
            patch.object(self.accounts, "_request_access_token_refresh") as oauth,
        ):
            account = self.accounts.fetch_remote_info("access-test")
        self.assertEqual(account["access_token"], "access-new")
        self.assertEqual([call.args[0] for call in backend.call_args_list], ["access-test", "access-new"])
        oauth.assert_not_called()

    def test_invalid_cpa_account_is_retained_for_future_sync(self):
        self.import_account()
        with patch.dict(config.data, {"auto_remove_invalid_accounts": True}):
            self.assertFalse(self.accounts.remove_invalid_token("access-test", "test"))
        self.assertEqual(self.accounts.get_account("access-test")["status"], "异常")
        self.assertEqual(self.accounts.list_cpa_tokens(), ["access-test"])

    def test_background_watcher_checks_cpa_accounts_even_when_abnormal(self):
        from api.support import start_limited_account_watcher

        self.import_account()
        self.accounts.update_account("access-test", {"status": "异常"})
        stop = Mock()
        stop.is_set.side_effect = [False, True]
        with (
            patch("api.support.account_service", self.accounts),
            patch("api.support.Thread") as thread,
            patch.object(self.accounts, "refresh_accounts") as refresh,
            patch.object(self.accounts, "keepalive_refresh_tokens") as keepalive,
        ):
            start_limited_account_watcher(stop)
            thread.call_args.kwargs["target"]()
        refresh.assert_called_once_with(["access-test"])
        keepalive.assert_not_called()
        stop.wait.assert_called_once()

    def test_cpa_accounts_are_excluded_from_oauth_expiry_and_keepalive_lists(self):
        self.import_account()
        self.accounts.update_account("access-test", {"last_token_refresh_at": "2000-01-01T00:00:00+00:00"})
        with patch.object(self.accounts, "_token_needs_refresh", return_value=True):
            self.assertEqual(self.accounts.list_expiring_access_tokens(), [])
        self.assertEqual(self.accounts.list_refresh_token_keepalive_tokens(), [])
        self.accounts.update_account("access-test", {"status": "禁用"})
        self.assertEqual(self.accounts.list_cpa_tokens(), [])

    def test_cpa_accounts_do_not_use_password_relogin(self):
        self.import_account()
        self.accounts.update_account("access-test", {"status": "异常", "email": "test@example.com", "password": "test"})
        with patch("services.account_service.Thread") as thread:
            result = self.accounts.re_login_accounts(["access-test"])
        self.assertEqual(result["skipped"], 1)
        thread.assert_not_called()

    def test_independent_codex_account_still_uses_oauth_refresh(self):
        self.accounts.add_account_items([{
            "access_token": "independent", "source_type": "codex", "refresh_token": "independent-refresh",
        }])
        with patch.object(self.accounts, "_request_access_token_refresh", return_value={
            "access_token": "independent-new", "refresh_token": "independent-refresh-new",
        }) as oauth:
            self.assertEqual(self.accounts.refresh_access_token("independent", force=True), "independent-new")
        self.assertEqual(oauth.call_args.args[0], "independent-refresh")
        self.session.get.assert_not_called()


if __name__ == "__main__":
    unittest.main()
