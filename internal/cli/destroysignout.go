package cli

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/keelbox/keelbox/internal/config"
)

// What a deleted server leaves valid elsewhere: before keelbox destroy
// deletes a server it can reach, the box signs out of Tailscale, which
// keelbox set up there; the sign-ins keelbox never handled are listed with
// where to revoke them.

// signOutTimeout bounds the sign-out: a box that does not answer must not
// hold the deletion up.
const signOutTimeout = 30 * time.Second

// signOutTailscale expires the box's Tailscale node key as the admin, over
// SSH. The logout runs detached a second later, so the SSH session, which
// may itself run over the tailnet, ends first. Tests replace it.
var signOutTailscale = func(ctx context.Context, cfg *config.Config, ip string, o options) error {
	ctx, cancel := context.WithTimeout(ctx, signOutTimeout)
	defer cancel()
	s := sshTarget(cfg, reach(ctx, cfg, publicAddr(cfg, ip), io.Discard), o, io.Discard, io.Discard)
	s.ConfirmKeys = nil // a box about to be deleted gets no new host key trusted
	if o.sshUser != "" {
		s.User = o.sshUser
	}
	_, err := s.Output(ctx, "sudo -n true && (nohup sh -c 'sleep 1; sudo -n tailscale logout' </dev/null >/dev/null 2>&1 &)")
	if err == nil {
		// The logout starts a second after the session ends; the server must
		// still be there when it reaches Tailscale.
		signOutWait(ctx)
	}
	return err
}

// signOutWait gives the detached logout time to run; tests replace it.
var signOutWait = func(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
	}
}

// destroySignOut runs before the server goes. It says what it did, and
// never stops the deletion.
func destroySignOut(ctx context.Context, cfg *config.Config, ip string, o options, stdout io.Writer) (signedOut bool) {
	if !cfg.Tailscale() {
		return false
	}
	st := o.style
	if err := signOutTailscale(ctx, cfg, ip, o); err != nil {
		say(stdout, st, st.Bang(), fmt.Sprintf("could not sign %s out of Tailscale (%v); remove it in the Tailscale admin console", cfg.Box, firstLine(err.Error())))
		return false
	}
	say(stdout, st, st.Tick(), "asked "+cfg.Box+" to sign out of Tailscale")
	return true
}

// stillValid runs before the local records go. It names every service: an
// agent taken out of the config stays on the box with its sign-in, and the
// owner may have signed in there without keelbox. Where the config and the
// records do not show a sign-in, the line says "if".
func stillValid(cfg *config.Config, signedOut bool, stdout io.Writer) {
	st, _ := loadUpState(cfg)
	_, reached := loadRecord(cfg)
	fmt.Fprintf(stdout, "\nAfter deleting the %s, check and revoke any remaining access for %s.\n", machineNoun(cfg), cfg.Box)
	ts := "if the box joined your tailnet, remove the machine"
	switch {
	case signedOut:
		ts = "check that the machine has expired and remove it"
	case reached:
		ts = "remove the machine"
	}
	fmt.Fprintf(stdout, "  Tailscale  %s at https://login.tailscale.com/admin/machines\n", ts)
	signIn := func(name, label, service string, configured bool, action string) {
		if !configured || !st.done(stageSignedIn) || contains(st.Left, name) {
			action = "if you signed in to " + service + " on it, " + action
		}
		fmt.Fprintf(stdout, "  %-11s%s\n", label, action)
	}
	signIn("gh", "GitHub", "GitHub", cfg.GH(), "revoke the agent's token at https://github.com/settings/personal-access-tokens or GitHub CLI at https://github.com/settings/applications")
	signIn(config.AgentClaudeCode, "Claude", "Claude", cfg.HasAgent(config.AgentClaudeCode), "revoke the box's sign-in in your Claude account settings")
	signIn(config.AgentCodex, "OpenAI", "Codex", cfg.HasAgent(config.AgentCodex), "revoke the box's sign-in in your ChatGPT or OpenAI account settings")
	signIn(config.AgentAntigravity, "Google", "Antigravity", cfg.HasAgent(config.AgentAntigravity), "review access in your Google account and revoke the box's sign-in")
	signIn(config.AgentOpenCode, "OpenCode", "OpenCode", cfg.HasAgent(config.AgentOpenCode), "revoke access with each provider you connected")
	fmt.Fprintln(stdout, "  Other      revoke any other sign-ins, tokens, API keys and deploy keys you gave the agent")
	fmt.Fprintf(stdout, "More: %s/guides/removing-a-box#what-stays-elsewhere\n", docsURL)
}
