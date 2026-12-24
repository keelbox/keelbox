# 0113: Errors of Remote Control's first run stop at the answers

Date: 2026-12-24. Status: accepted. Builds on ADR 0014 (sign-in from the laptop) and ADR 0073 (the first run ends by itself), and changes two points of ADR 0073: when keelbox says "Both answers are in", and what of the run's stderr reaches the terminal. The rest of both stands.

## Context
On a real box Claude Code 2.1.358 ended its first run by itself a moment after the second yes, and printed `Error:` with nothing after it. Both answers had been recorded, and the service started next stayed up. The user was left with an error that says nothing, and keelbox, which had not ended that run, did not say that the answers were in.

What is known of Claude Code's streams, from its public npm packages, read as text and not run:
- In 2.1.311 and 2.1.335, whose JavaScript is readable, both questions and the text around them go to stdout. Errors go to stderr. The trust question needs stdin and stdout to be terminals and does not look at stderr.
- In 2.1.335, when the server cannot register with Anthropic after both answers, it writes `Error: ` and the failure's message to stderr and exits. A failure without a message gives the line the user saw. That this is what happened is likely, not proven.
- That same place reports "Remote Control environments are not available for your account." So a real error can come after both answers too. Other reasons an account cannot use Remote Control, such as an organisation's policy, are checked before the questions.
- The packages looked at from 2.1.345 on, 2.1.358 among them, hold bytecode only, and 2.1.352 made the trust question a menu (changelog). Which stream that menu uses is not known. In 2.1.335 the menu of `claude purge` goes to stdout or stderr, whichever is a terminal, and the offer to install the background service is made only if stderr is one. So a question on stderr, or none without a terminal there, is possible.

Options:
- Keep stderr in a file until the run ends. A question asked on stderr would be hidden, and the menu may be one.
- Run on the terminal's alternate screen. Everything goes when the run ends, real errors too.
- Explain the error away in words. The user still sees it.
- Pass stderr on until both answers are in, and not after.

## Decision
- **A relay on the box, for stderr only.** The terminal run is `python3 -I -c <relay> <check> claude remote-control ...`. The relay starts the server with the terminal's own stdin and stdout, and with a pseudo-terminal of the same size as stderr, so that Claude Code still sees three terminals. It writes what arrives there to the terminal at once, except when the check of ADR 0073 says at that moment that both answers are in: then it drops it. Any other answer of the check, also "cannot tell", shows the text.
- **No question can be hidden by it**, whichever stream it is asked on: a question comes before its answer.
- **The rules of ADR 0014 hold.** stdin and stdout are not touched. The relay looks at none of the text, keeps none of it and sends none of it anywhere but the terminal; keelbox on the user's computer reads nothing. The check still gives an exit code only.
- **Ctrl-C works as before.** It reaches the server, and the relay ends when the server has. The relay changes no setting of the user's terminal. Claude Code writes "show the cursor" to stderr when that is a terminal (seen in 2.1.335), which may be dropped with the rest, so after the run keelbox writes the sequences it already uses after a lost connection.
- **No relay when the check cannot tell before the run** (no `python3`, a file it cannot parse): the server runs on the terminal directly.
- **"Both answers are in" says what the box records after the run**, whoever ended it: keelbox, Claude Code or the user.
- **A real error after both answers is shown when it matters.** If the service then does not stay up, keelbox shows the last five lines of its journal on the user's terminal, before the message that names the full log. The service runs the same command, so an error that lasts is there too.

## Consequences
- What Claude Code writes to stderr after both answers, warnings too, is not shown when the service runs. The service's own errors are in the journal.
- Text on stderr reaches the terminal a fraction of a second later than before: the time of one check.
- If Claude Code renames the two keys, the check answers "not yet" for ever and all errors are shown, as before this change.
- Should Claude Code write the empty error to stdout, it would still show.
- Covered by unit tests that run the real relay against a stand-in Claude Code: an empty error after both answers, errors before them or when it cannot be told, a question on stderr, an interrupt by keelbox and by Ctrl-C. A run with a real account is still a check by hand (ADR 0023).
