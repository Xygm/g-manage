package main

import "testing"

// Gmail 未读订阅：认出账号本人、Google 安全提醒排最前、验证码只在有「code / 验证码」字样时提取（不把日期金额当验证码）。
func TestParseGmailFeed(t *testing.T) {
	raw := `<?xml version="1.0" encoding="UTF-8"?>
<feed version="0.3" xmlns="http://purl.org/atom/ns#">
<title>Gmail - Inbox for davutbayar438@gmail.com</title>
<tagline>New messages in your Gmail Inbox</tagline>
<fullcount>5</fullcount>
<entry>
<title>Your verification code</title>
<summary>Your code is 482913. It expires in 10 minutes.</summary>
<link rel="alternate" href="https://mail.google.com/mail?account_id=davutbayar438@gmail.com&amp;message_id=1&amp;view=conv&amp;extsrc=atom" type="text/html" />
<issued>2026-11-27T09:15:00Z</issued>
<author><name>OpenAI</name><email>noreply@tm.openai.com</email></author>
</entry>
<entry>
<title>Google One：您的订阅将于 2026-12-25 续订</title>
<summary>费用为 JPY 2900</summary>
<link rel="alternate" href="https://mail.google.com/mail?message_id=2" type="text/html" />
<issued>2026-11-26T08:00:00Z</issued>
<author><name>Google One</name><email>googleone-noreply@google.com</email></author>
</entry>
<entry>
<title>安全提醒：有新设备登录了您的账号</title>
<summary>Windows 设备上的 Chrome 刚刚登录了</summary>
<link rel="alternate" href="https://mail.google.com/mail?message_id=3" type="text/html" />
<issued>2026-11-27T02:42:00Z</issued>
<author><name>Google</name><email>no-reply@accounts.google.com</email></author>
</entry>
</feed>`
	info, owner, err := parseGmailFeed([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if owner != "davutbayar438@gmail.com" || info.Status != mailOK || info.Unread != 5 || len(info.Items) != 3 {
		t.Fatalf("owner=%q status=%q unread=%d items=%d", owner, info.Status, info.Unread, len(info.Items))
	}
	if !info.Items[0].Security || info.Items[0].From != "Google" {
		t.Fatalf("security alert not first: %+v", info.Items[0])
	}
	if info.Items[1].Code != "482913" || info.Items[1].Security {
		t.Fatalf("code mail: %+v", info.Items[1])
	}
	if info.Items[2].Code != "" || info.Items[2].Security {
		t.Fatalf("billing mail misdetected: %+v", info.Items[2])
	}
}
