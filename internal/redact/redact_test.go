package redact

import (
	"strings"
	"testing"
)

func TestRedactsSecrets(t *testing.T) {
	cases := []struct {
		name, in, kind, mustKeep string
	}{
		{"anthropic", "use sk-ant-api03-AbCdEfGhIjKlMnOpQrStUvWx123 for it", "anthropic-key", "for it"},
		{"openai", "key is sk-proj-abcdefghijklmnopqrstuvwx1234", "openai-key", "key is"},
		{"github", "ghp_" + strings.Repeat("aB3", 12) + " works", "github-token", "works"},
		{"aws", "AKIAIOSFODNN7EXAMPLE in env", "aws-access-key", "in env"},
		{"slack", "xoxb-1234567890-abcdefghij", "slack-token", ""},
		{"jwt", "token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U", "jwt", "token"},
		{"bearer", "Authorization: Bearer abcdef1234567890abcdef", "bearer-token", "Bearer "},
		{"url creds", "postgres://admin:s3cretpw@db.local:5432/app", "url-credentials", "postgres://admin:"},
		{"assigned", "DB_PASSWORD=hunter2hunter2", "assigned-secret", "DB_PASSWORD="},
		{"json", `{"api_key": "abc123def456"}`, "assigned-secret", `"api_key": `},
		{"stated", "my password is Tr0ub4dor&3 ok", "stated-password", "my password is "},
		{"pem", "-----BEGIN RSA PRIVATE KEY-----\nMIIEow\n-----END RSA PRIVATE KEY-----", "private-key", ""},
		{"entropy", "random Xk9vQ2mZ7pL4wR8tY1nB6cF3hJ5dG0sA here", "high-entropy-string", "here"},
		{"entropy with dashes", "key Xk9vQ2mZ7pL4wR8tY1nB6cF3-hJ5dG0sAq here", "high-entropy-string", "here"},
		{"aws secret", "aws_secret_access_key=wJalrXUtnFEMI/K7MDENG/bPxRfiCYq8Zr2mN4kd", "assigned-secret", "aws_secret_access_key="},
		{"numeric password", "db password: 84629173", "assigned-secret", "password: "},
		{"npm", "npm token npm_Ab12Cd34Ef56Gh78Ij90Kl12Mn34Op56Qr78 here", "npm-token", "here"},
		{"huggingface", "hf token hf_AbCdEfGhIjKlMnOpQrStUvWxYz0123456789", "huggingface-token", "hf token"},
		{"twilio", "twilio " + "SK" + strings.Repeat("0a1b", 8) + " ok", "twilio-key", "ok"},
		{"uuid api key", "heroku api key 3f1c2a9e-8b7d-4c6e-a5f4-0e9d8c7b6a51 rotate it", "stated-secret", "rotate it"},
		{"stated token", "the deploy token is a1b2c3d4e5f6a7b8c9d0e1f2 now", "stated-secret", "the deploy token is "},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := Text(c.in)
			if !r.Changed() {
				t.Fatalf("nothing redacted in %q", c.in)
			}
			found := false
			for _, k := range r.Kinds {
				if k == c.kind {
					found = true
				}
			}
			if !found {
				t.Errorf("kinds = %v, want %s (text %q)", r.Kinds, c.kind, r.Text)
			}
			if !strings.Contains(r.Text, "[REDACTED:") {
				t.Errorf("no marker in %q", r.Text)
			}
			if c.mustKeep != "" && !strings.Contains(r.Text, c.mustKeep) {
				t.Errorf("lost context %q: %q", c.mustKeep, r.Text)
			}
		})
	}
}

func TestLeavesOrdinaryTextAlone(t *testing.T) {
	for _, in := range []string{
		"my favorite editor is neovim",
		"commit 5d3b3c9a1f0e2d4c6b8a0f1e3d5c7b9a2f4e6d8c fixed it",
		"id 550e8400-e29b-41d4-a716-446655440000",
		"set password: <your password> in the config",
		"token=${GITHUB_TOKEN}",
		"the password reset flow is broken",
		"api_key = os.getenv(\"KEY\")",
		"see internal/webapi/static/landing.css for the styles",
		"sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
		// false positives found in real captured data
		"texture `MetalPlates017A_2K-JPG_AmbientOcclusion.jpg` - 1,497,616 B",
		"File: Huihui-DeepSeek-V4-Flash-BF16-abliterated-ds4-Q4_K.gguf (154GB)",
		"saved to /home/me/Videos/glitchpost_breaking_news_stinger_v2.mp4",
		"repo huihui-ai/Huihui-DeepSeek-V4-Flash-abliterated-ds4-GGUF",
		"I added compression.threshold_tokens: 120000. It still parses",
		"max_tokens = 4096",
		`"auth_token_required": true`,
		"session_key: none",
		"the token budget for this run is about 120000",
		"plan the secret santa-gift-exchange-2026-plan doc",
		"the access token expiry is 3600 seconds",
		"api key rotation-policy-documentation-page is out of date",
	} {
		if r := Text(in); r.Changed() {
			t.Errorf("redacted ordinary text %q -> %q (%v)", in, r.Text, r.Kinds)
		}
	}
}

func TestServerLogins(t *testing.T) {
	for _, c := range []struct{ in, gone string }{
		{"connect to my instance using ssh -p 8467 root@203.0.113.24 please", "203.0.113.24"},
		{"ssh deploy@build.example.org then run make", "deploy@build.example.org"},
		{"scp file.tar ubuntu@10.0.0.5:/tmp", "10.0.0.5"},
		{"the box is admin@198.51.100.9", "198.51.100.9"},
	} {
		r := Text(c.in)
		if strings.Contains(r.Text, c.gone) || !r.Changed() || r.Kinds[0] != "server-login" {
			t.Errorf("%q -> %q %v", c.in, r.Text, r.Kinds)
		}
	}
	// the command and its options stay, only the login goes
	if r := Text("ssh -p 8467 root@203.0.113.24"); r.Text != "ssh -p 8467 [REDACTED:server-login]" {
		t.Errorf("got %q", r.Text)
	}
	for _, keep := range []string{
		"email jane@example.com about the invoice",
		"tunnel to 127.0.0.1:8080 then open the page",
		"the server is at 203.0.113.24",
		"npm install @types/node",
	} {
		if r := Text(keep); r.Changed() {
			t.Errorf("redacted %q -> %q", keep, r.Text)
		}
	}
}
