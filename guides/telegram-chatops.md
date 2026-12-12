# Telegram buttons

Incident messages in Telegram carry **Acknowledge**, **Snooze 1h** and **Resolve** buttons. A button press acts as
the **OpenDuty member who pressed it**, with that member's role, and the incident timeline and audit log name them.
Nobody can act just by being in the chat or by forwarding the message.

## What people see

- **Not linked yet:** the press does nothing and a pop-up says how to link. Anyone who can see the message can
  press the button, so this is the normal case for a shared chat.
- **Linked, role allows it:** the button works and the answer says what happened ("Acknowledged").
- **Linked, but a viewer:** the pop-up says the role does not allow responding. The incident is left alone.
- The timeline shows the actor as `telegram:<username>` (or the numeric Telegram id when the account has no
  username). A display name is never used, because it can be set to anything.

## Link a Telegram account

1. Open a **private chat** with the OpenDuty bot and send `/link`. The bot replies with a code like `ABCD-EFGH`.
2. In OpenDuty open **My settings**, find **Telegram**, and enter the code.

The code works once and expires after 10 minutes. Sending `/link` again replaces the old code. The bot only hands
out a code in a private chat: in a group everyone would see it, and the first person to enter it would link your
Telegram account to *theirs*. A Telegram account is linked to one OpenDuty account at a time; linking it again
moves it. Send `/unlink` to the bot, or use **Unlink** in settings, to remove the link. `/help` lists the commands.

The Telegram card in settings only appears when the bot is connected (see below).

## Connect the bot

1. Create a bot with BotFather and set `OPENDUTY_TELEGRAM_BOT_TOKEN` on the server that sends notifications.
2. Choose a long random secret and set `OPENDUTY_TELEGRAM_WEBHOOK_SECRET` on the core server. Without it the
   webhook refuses everything.
3. Point Telegram at your core server, passing the same secret:

   ```
   curl "https://api.telegram.org/bot$TOKEN/setWebhook" \
     --data-urlencode "url=https://openduty.example.com/webhooks/telegram" \
     --data-urlencode "secret_token=$SECRET" \
     --data-urlencode 'allowed_updates=["message","callback_query"]'
   ```

Telegram sends the secret in a header and OpenDuty compares it in constant time. Replies are returned in
Telegram's webhook-response form, so core makes no outbound call to Telegram.

## Limits

- The message is not edited after someone acts, so it keeps its buttons. A second press answers with the current
  state ("already resolved") instead of repeating the action.
- Buttons act on the incident's own organization. Someone linked to an account that is not a member of that
  organization is refused like a viewer.
- Telegram's callback data allows 64 bytes, so a button carries a short signed tag for one action on one incident,
  nothing else. The tag is not a credential: identity comes from the link.
- Tested with updates built the way Telegram sends them, **not yet against a live Telegram bot**.
