#!/usr/bin/env python3
"""psql 錯誤訊息不得洩漏密碼 —— 跑法:python3 -m unittest test_mask_dsn -v

實際外洩過:psql 逾時,`RuntimeError(f"psql 執行失敗: {e}")` 把
`TimeoutExpired` 的 `str()` 印出來,而它含**整個 argv**,DSN 就在裡面。
輸出進了 stdout → session transcript → 可能被複製進報告與 handoff。
"""
import os
import subprocess
import unittest
from pathlib import Path
from unittest import mock

from lib.db import _redact_dsn, fetch_tasks, mask_dsn

# ⚠ 夾具的假密碼 NEVER 借用真實供應商的憑證前綴(本檔第一版借了 Aiven 服務密碼那個前綴)。
# GitHub Push Protection 掃的是**樣態**,不知道你這串是假的 —— 實測整個 push 被擋下,
# 而唯一的「解法」會是去點 unblock URL,那等於為一個假值訓練自己繞過秘密掃描。
PW = "pw-DUMMY-NOT-A-REAL-SECRET"
DSN = f"postgres://avnadmin:{PW}@pg-x.aivencloud.com:23118/db?sslmode=require"


class TestMaskDsn(unittest.TestCase):
    def test_masks_password_in_plain_dsn(self):
        out = mask_dsn(DSN)
        self.assertNotIn(PW, out)
        self.assertIn("avnadmin:***@", out)

    def test_masks_password_inside_exception_str(self):
        """**這條是本檔存在的理由**:洩漏不是從我們印的字串來的,是從例外物件的
        `str()` 來的 —— 它把整個 argv 塞進去。只遮自己組的訊息擋不到這條路。"""
        e = subprocess.TimeoutExpired(cmd=["psql", DSN, "--csv", "-c", "SELECT 1"], timeout=30)
        out = mask_dsn(e)
        self.assertNotIn(PW, out)

    def test_masks_in_called_process_error(self):
        e = subprocess.CalledProcessError(returncode=2, cmd=["psql", DSN])
        self.assertNotIn(PW, mask_dsn(e))

    def test_leaves_non_credential_text_alone(self):
        """反向:沒有密碼的文字不得被改動。缺這條,把 mask 寫成「一律回固定字串」
        也會讓上面每條變綠,而那會把錯誤訊息本身毀掉。"""
        msg = "psql: connection to server at pg-x.aivencloud.com port 23118 failed"
        self.assertEqual(mask_dsn(msg), msg)

    def test_masks_keyword_form(self):
        # [F1224-205] libpq keyword/value form, bare and quoted with spaces
        out = mask_dsn(f"host=h user=u password={PW} dbname=x")
        self.assertNotIn(PW, out)
        self.assertIn("password=*** dbname=x", out)
        out = mask_dsn(f"password = '{PW} second-part' host=h")
        self.assertNotIn(PW, out)
        self.assertNotIn("second-part", out)
        self.assertIn("host=h", out)

    def test_masks_query_form(self):
        # [F1224-205] password passed as a URI query parameter
        out = mask_dsn(f"postgres://h/x?sslmode=require&password={PW}")
        self.assertNotIn(PW, out)
        self.assertIn("password=***", out)

    def test_masks_raw_at_in_password(self):
        # [F1224-205] an unencoded "@" must not end the masked span early
        out = mask_dsn(f"postgres://u:p@{PW}@h/db")
        self.assertNotIn(PW, out)
        self.assertIn("u:***@h/db", out)

    def test_masks_quote_in_password(self):
        # a quote in the password must not end the masked span early
        for head in ("p'", 'p"', "p@x'"):
            with self.subTest(head=head):
                out = mask_dsn(f'invalid connection option ""postgres://u:{head}{PW}@h/db?sslmode"')
                self.assertNotIn(PW, out)
                self.assertIn("u:***@h/db?sslmode", out)

    def test_password_alone_in_psql_message_is_masked(self):
        # psql prints an undecodable password on its own, with no URL around it,
        # so only the DSN we hold can tell that the text is a password.
        for dsn in (f"postgres://u:p%zz{PW}@h/db", f"postgres://u@h/db?password=p%zz{PW}&sslmode=require"):
            failed = subprocess.CompletedProcess(
                args=[], returncode=2, stdout="",
                stderr=f'psql: error: invalid percent-encoded token: "p%zz{PW}"\n')
            env = {"DATABASE_URL": dsn, "PGSSLROOTCERT": "/nonexistent/ca.pem"}
            with self.subTest(dsn=dsn.replace(PW, "<pw>")), \
                    mock.patch("lib.db.subprocess.run", return_value=failed), \
                    mock.patch.dict(os.environ, env, clear=True), \
                    self.assertRaises(RuntimeError) as caught:
                fetch_tasks(Path("/nonexistent/.env.local"))
            self.assertNotIn(PW, str(caught.exception))
            self.assertIn('invalid percent-encoded token: "***"', str(caught.exception))

    def test_password_piece_read_as_host_is_masked(self):
        # libpq takes the text after the first unencoded "@" as the host name
        dsn = f"postgres://u:p@{PW}@h/db"
        out = _redact_dsn(f'could not translate host name "{PW}@h" to address', dsn)
        self.assertEqual(out, 'could not translate host name "***@h" to address')

    def test_password_cut_by_psql_is_masked(self):
        # psql cuts a DSN it cannot read as a URI at "=", at spaces and at the
        # separators of a URI, and prints a percent-encoded piece decoded.
        cases = (
            (f'"postgres://u:{PW}==@h/db?sslmode=require"', f'invalid connection option ""postgres://u:{PW}"'),
            (f"postgres://u:a@{PW}?x=1@h/db", f'could not translate host name "{PW}" to address'),
            (f"postgres://u:p%40{PW}@h/db", f'could not translate host name "p@{PW}" to address'),
            (f"postgres://h/db?password=first&{PW}&sslmode=require", f'missing key/value separator "=" in URI query parameter: "{PW}"'),
            (f"postgres://h:5432/db?password=a%zz@{PW}", f'invalid percent-encoded token: "a%zz@{PW}"'),
            (f"host=h password=first {PW} dbname=d", f'missing "=" after "{PW}" in connection info string'),
            (f"host=h password='first {PW}' dbname=d", f'missing "=" after "{PW}\'" in connection info string'),
        )
        for dsn, message in cases:
            with self.subTest(message=message.replace(PW, "<pw>")):
                out = mask_dsn(_redact_dsn(message, dsn))
                self.assertNotIn(PW, out)
                self.assertIn("***", out)

    def test_a_run_of_short_pieces_is_masked(self):
        # psql cuts at one separator only, so what it prints can hold several pieces
        # that are each too short to look for on their own.
        out = _redact_dsn('could not translate host name "Rq&2Zp=w9Lx@h" to address',
                          "postgres://u:k7@Rq&2Zp=w9Lx@h/db")
        self.assertEqual(out, 'could not translate host name "***@h" to address')

    def test_a_longer_piece_is_masked_before_a_shorter_one_inside_it(self):
        out = _redact_dsn('host name "summer2024Winter"', "postgres://u:summer@summer2024Winter@h/db")
        self.assertEqual(out, 'host name "***"')

    def test_quote_inside_a_quoted_password_is_masked(self):
        out = _redact_dsn(f'missing "=" after "{PW}\'" in connection info string',
                          f"host=h password='ab'{PW}' dbname=d")
        self.assertNotIn(PW, out)

    def test_ordinary_messages_stay_readable(self):
        dsn = f"postgres://h:5432/db?sslmode=require&password={PW}@x"
        for message in ('password authentication failed for user "u"', 'invalid sslmode value: "requires"',
                        'connection to server at "h", port 5432 failed: Connection refused'):
            self.assertEqual(mask_dsn(_redact_dsn(message, dsn)), message)

    def test_short_password_does_not_garble_the_message(self):
        # a short value would also match ordinary words in the message
        self.assertEqual(_redact_dsn("psql: error", "postgres://u:sql@h/db"), "psql: error")

    def test_masks_empty_user(self):
        # [F1224-205] scheme://:password@host
        self.assertNotIn(PW, mask_dsn(f"postgres://:{PW}@h/x"))

    def test_empty_dsn_is_not_substituted(self):
        # [F1224-206] replacing "" would put the marker between every character
        self.assertEqual(_redact_dsn("psql failed", ""), "psql failed")

    def test_url_without_password_is_untouched(self):
        """`scheme://host/path`(無憑證)不得被誤改 —— 那會讓一般 URL 在錯誤訊息裡變形。"""
        msg = "see https://github.com/owner/repo/pull/1 for context"
        self.assertEqual(mask_dsn(msg), msg)


if __name__ == "__main__":
    unittest.main()
