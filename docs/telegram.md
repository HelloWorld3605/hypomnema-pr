# The owner's Telegram: making the api_id and linking it

Hypomnema reads and writes the owner's personal Telegram as one more device of his account, a user client of
Telegram's API, never a bot ([issue #1184](https://github.com/kl3inIT/hypomnema/issues/1184); how it works is in
[ARCHITECTURE.md](../ARCHITECTURE.md), "Telegram"). A user client needs the owner's own `api_id` and `api_hash`, which
only he can make, once, for his phone number. The Telegram card on **Settings › Integrations** says **Not set up**
until both are available.

Needs: a control plane of a release with #1184 and a vault key (`HYPOMNEMA_VAULT_KEYS`). Telegram watches accounts
that log in with unofficial clients; the owner accepted that risk on his main account (2026-11-28). Hypomnema never
sends in bulk, sends only what he approved, and never marks a chat as read.

1. **Make the application.** Sign in at [my.telegram.org](https://my.telegram.org) with the phone number of the
   account (Telegram sends the code to the Telegram app), open **API development tools**, and fill in the form: an
   app title and a short name of your choice (such as Hypomnema, `hypomnema`), platform Desktop. The page then shows
   the `api_id` (a number) and the `api_hash` (32 hexadecimal characters). There is one per phone number; if the page
   already shows them, use those. Never share them: they are as private as a password.
2. **Set up.** On **Settings › Integrations**, press **Set up** on the Telegram card, paste both values and
   press **Save**. The vault keeps them together as the generic secrets `telegram-api-id` and `telegram-api-hash`.
   Existing values entered in the Vault still work. Both values are write-only.
3. **Link.** Saving opens the QR code for the default name `main`. If you already set up Telegram, press **Link phone**,
   choose a name and press **Show the code**. Before the code shows, the dialog has **Use in chats**, on for a new
   account since it is your own: your Bots with no limit on their Connections (named there) may use it when you ask
   them yourself. Switch it off there to keep it from every Bot; linking again keeps what it has. On your phone, open Telegram › Settings › Devices › **Link Desktop Device**
   and scan the code. If your account has a two-step password, the dialog asks for it and shows your hint.
   Type the password and press **Continue**. If you cannot scan the QR code, press **Use phone number** and type your
   number with its
   country code, then the code Telegram sends to your app, then the password if asked. A wrong code or password is
   asked again. The card then says **Linked**, and Telegram's list of devices shows "Hypomnema".
4. **Give it to a Bot.** A Bot with no limit on its Connections has it once **Use in chats** is on; a Bot with a
   list needs `telegram:main` allowed on its page too. The Bot then has
   `telegram_chats`, `telegram_messages`, `telegram_media`, `telegram_history` and `telegram_send`, exactly as it has
   WhatsApp's tools:
   - **On your turn only**: a call made after someone else spoke last in the Bot's chat is refused, with two
     exceptions WhatsApp has too. A Routine you set to read your accounts (a read run) uses the four reading tools
     in its runs, never `telegram_send`. A send you approved once runs on that approval when the Bot wakes after
     your turn ended, once.
   - **Each send waits for your approval** (the action `telegram.send`, as `whatsapp.send`): the Approval shows the
     chat, the text, the file and what it replies to. Answering **Approve for this chat** instead of **Approve**
     lets the Bot's later sends in that same chat run without asking again, for the rest of that chat; **Never** on the
     Connection's actions (Integrations › What agents may do) refuses them all. This is WhatsApp's behaviour,
     unchanged for Telegram.
   Which Telegram chats the secretary reads is on the Inbox's chats page (gear icon), tab Telegram: direct chats and
   groups on, bots, accounts Telegram marks verified, support, scam or fake, and channels off by default, by
   Telegram's own flags only (a group's name never makes it a bot). The secretary's triage reads the chats that are on and
   turns a message waiting for your answer into an Inbox item from Telegram; your own reply in that chat, or **Send**
   on the item's draft (a reply to the message it came from), closes it. Its triage runs read only and never send.

To stop, press **Disconnect** on the Integrations page. It ends the session at Telegram and forgets what was kept.

To change the credentials later, press **Replace credentials** on the Telegram card, enter both values, then link
your account again. If you have several accounts, choose the label of the account to link and repeat for the others.
