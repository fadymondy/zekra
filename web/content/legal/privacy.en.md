# Zekra Privacy Policy

Last updated: [CONFIRM: publication date] · Applies to: the Zekra website (zekra.dev), the Zekra web app (app.zekra.dev), the iPhone and Android apps, **Zekra Desktop for Windows and macOS** [CONFIRM: and Linux, if the Linux builds are offered], and the Zekra API, MCP server and command line.

This is one policy for every way you can use Zekra. Section 6 is specific to Zekra Desktop. Text marked [CONFIRM: …] is waiting for confirmation by Fady Mondy and is removed before publication.

## 1. Who is responsible

Zekra (ذكرى) is built and run by **Fady Mondy**, Heliopolis, Cairo, Egypt [CONFIRM: the legal entity that will operate Zekra, for example the one-person company in formation]. Contact for anything in this policy: **info@3x1.io**, +20 120 786 0084 (phone or WhatsApp) [CONFIRM: a dedicated privacy address, for example privacy@zekra.dev].

## 2. What we collect

| Data | What it is | Where it comes from |
|---|---|---|
| Account | Email address, password (stored only as a one-way hash), display name, time zone, profile photo if you add one, the identifier of a sign-in provider you link (Google, GitHub, and Apple on iPhone), two-factor settings and recovery codes | You, and the sign-in provider |
| Your content | Brains, memories, notes and their versions, files and images, presentations, share links, and secrets you store in a brain's vault (encrypted with AES-256-GCM) | You, and AI agents you connect |
| Connections | Push notification tokens (if you turn notifications on), pairings with your phone camera, and access tokens for AI agents and the command line (MCP connections) | You |
| Sign-in sessions | Session identifiers and the times they were created and last used [CONFIRM: also the device and browser name] | Your device |
| Technical logs | IP address, request time, browser or app version, and error details, kept to run and protect the service [CONFIRM: retention period for server logs] | Your device |
| Audit trail | Security-relevant events (sign-in, deletion, administration) with your user id and a one-way hash of your email | Our systems |
| App analytics and crash data | On the iPhone, Android and web apps only: Google Firebase Analytics (screen types and some actions, never your notes or ids) and Crashlytics (crash details, not linked to your account). **Zekra Desktop does not send analytics or crash reports** [CONFIRM: verified in version 0.1.0] | Your device |
| "Report a problem" | The message you write, device details, and an optional screenshot and email, sent to our issue tracker (Mahaam) | You |
| Reports about content | If you report content, or someone reports yours: the report, the item reported, the action taken and the dates (see the Terms and "How to report content") [CONFIRM: retention of moderation records, proposal 12 months after the case is closed] | You, other users, our team |
| Website | Newsletter sign-up (email, language, source page, status, a one-time confirmation token), contact-form and chat messages with a random visitor id in a cookie, ordinary server logs, and aggregate traffic data if Google Analytics is switched on | You |

We do not sell personal data and we do not show advertising.

## 3. Why we use it

- **To provide Zekra:** to create your account, store and sync your brains, deliver messages, and connect agents you authorise. This is needed to perform our contract with you.
- **To keep Zekra safe:** to prevent abuse and fraud, secure accounts, and carry out content moderation under the Terms. Our legitimate interest, and in some cases a legal duty.
- **To improve Zekra:** aggregate app analytics and crash reports on mobile and web. Where the law requires it we ask for your consent first [CONFIRM: consent banner in the apps].
- **To contact you:** service emails (verification codes, password resets, export links, security notices). Newsletters only after you confirm by email, with an unsubscribe link in every message.
- **To meet legal duties:** for example to answer lawful requests from authorities.

## 4. AI features

Chat, translation, search and text recognition run on **Zekra's own self-hosted models**, and no third-party AI provider is configured for them [CONFIRM: production configuration; the software supports an optional third-party chat provider]. If a third-party provider is ever switched on, the app asks for your consent first and names the provider. When you connect an AI client such as Claude or Cursor to Zekra, that client sends your questions to its own provider under its own terms, and it can read only the brains you gave it access to.

## 5. Sharing and what other people can see

- A brain is shared with the people you invite. **Every member of a brain can see its content** (read access) and, with write access, can change it. Owners decide who is a member and at what level.
- A share link lets **anyone who has the link** view the item it points to. Delete the link to stop it.
- Members can see your display name [CONFIRM: and avatar and email address] next to what you add.
- Secrets in a vault can be listed (names and masked hints) by members with read access and shown in full only to members with write access.
- If you delete your account, brains you own alone are deleted. In brains someone else also owns, your membership ends and your contributions stay without your name.

## 6. Zekra Desktop (Windows and macOS)

Zekra Desktop is a native application for Windows and macOS. It is a client of the Zekra service (by default app.zekra.dev, which you can change in Settings). It loads only its own bundled interface, never a web page, and all network requests are made by the application to the Zekra server you choose.

**6.1 Signing in and your credentials.** You can sign in with email and password (and a two-factor code if you turned it on), or with Google or GitHub. The Google and GitHub steps happen in your **system browser**; the browser returns to the app through a `zekra://` link with a one-time code, which the app exchanges for a session. We receive your email address, name and the provider's account id (GitHub: the primary verified email, plus the profile scopes `read:user` and `user:email`). Sign in with Apple is offered on iPhone only. Your password is sent to the Zekra server to sign you in and is **never stored on your device**.

**6.2 Where the session token is kept.** After sign-in the app keeps a session token so you stay signed in. It is encrypted with the operating system's credential protection (Electron's safeStorage: on Windows the protection tied to your Windows user account, on macOS the login Keychain, under "Zekra Safe Storage") and the encrypted value is saved in the application's settings file. If a system offers no encryption, the token may be kept in the settings file unencrypted [CONFIRM: applies to some Linux systems only]. Signing out deletes the token from the device.

**6.3 What else is saved on your computer.** In the application's data folder (Windows: the Zekra folder under `%APPDATA%`; macOS: `~/Library/Application Support/Zekra`) [CONFIRM: exact folder names]:
- a settings file: server address, theme, language, the last brain you opened, who is signed in (name and email, not secret), window position, shortcuts, sync interval, update channel;
- the **offline copy** (6.4);
- the positions of note windows.

**6.4 The offline copy.** "Keep an offline copy" is **on by default**. The app saves on this computer: the list of your brains, **every note with its full text**, version information (without the text of old versions), and the queue of edits you made while offline. It is stored separately for each account and server, as plain files readable by your operating-system user, and **it is not encrypted by Zekra**: we recommend disk encryption (BitLocker on Windows, FileVault on macOS). The offline copy stays on the device after you sign out [CONFIRM: the engineering team may change sign-out to clear it]. You can remove it at any time: **Settings → Sync & offline → Clear offline copy** [CONFIRM: exact button label] (unsynced edits are kept unless you confirm), switch the option off, or delete the data folder. **Uninstalling Zekra does not delete this folder**; delete it yourself if you want everything removed.

**6.5 Synchronisation.** When you are online the app sends your edits to the Zekra service and downloads changes over an encrypted connection: at start-up, when you return to the window, every few minutes (you set the interval), shortly after an edit, and when you press Sync Now. If the same note changed in two places, both versions are kept as a conflicted copy.

**6.6 Features that touch your computer.**
- Quick Capture (a global shortcut) saves text you choose or the clipboard, only when you use it. On macOS it can read the title and address of the front browser tab, only when you ask it to.
- Launch at login (Windows: a registry Run entry; macOS: a login item), notifications, and sharing a note by copying it or opening an email draft.
- Export to PDF is done on your computer.
- "Install for Claude Code / Cursor" writes Zekra's MCP address into your Claude Code or Cursor settings file, only after you confirm and after making a backup copy [CONFIRM: no credential is written].
- The app registers the `zekra://` link and the Markdown file types (.md, .markdown, .mdx).
- The app asks the operating system for only these permissions: clipboard, full screen and notifications. It does not use your camera, microphone or location.

**6.7 Updates.** Zekra Desktop checks for updates on GitHub Releases (github.com/fadymondy/zekra). GitHub therefore receives your IP address and the app version, under GitHub's own privacy statement. In Settings you can turn off automatic installation and choose the stable or the beta channel.

**6.8 What Zekra Desktop does not do.** No advertising, no sale of data, no third-party analytics, and no crash-reporting service.

## 7. Who processes data for us

We use only the providers needed to run Zekra, listed here by category [CONFIRM: the provider names and countries for each line before publication]:
- **Hosting and database:** [CONFIRM: provider and country].
- **Email delivery** (verification codes, password resets, export links): Resend [CONFIRM: production setup].
- **Sign-in:** Google, GitHub, and Apple (iPhone).
- **App analytics and crash reports** (iPhone, Android, web): Google Firebase.
- **Push notifications:** Apple and Google.
- **Issue tracking** for "Report a problem": Mahaam, a product of the same publisher.
- **Software updates** for Zekra Desktop: GitHub.
- **AI models:** self-hosted (section 4) [CONFIRM].

## 8. Where data is stored and transfers

Zekra's servers are located in [CONFIRM: country and provider]. The operator is in Egypt and some providers above are in other countries, so your data may be processed outside your country. We use contractual safeguards with our providers [CONFIRM: counsel to confirm the transfer mechanism].

## 9. How long we keep data and how to delete it

- **Your account and content:** until you delete your account.
- **Delete your account:** in the app, **Settings → Delete account**, or on the web (app.zekra.dev/en/account/delete), confirming with your password or a 6-digit code emailed to you (accounts that sign in with Google, Apple or GitHub use the code). You are signed out everywhere at once, and push tokens, MCP connections and camera pairings are removed. **You have 14 days to cancel.** After that we permanently delete your account, linked sign-in details, two-factor settings, preferences, notifications, and every brain you alone own with its notes, memories, files, presentations and secrets. Your Sign in with Apple tokens are revoked at Apple. If you cannot sign in, email info@3x1.io.
- **What stays:** brains owned by someone else keep your contributions without your name. The audit trail keeps your user id and a one-way hash of your email, with IP addresses cleared. Analytics and crash data were never linked to your account.
- **Backups and logs:** [CONFIRM: backup retention period and server log retention period].
- **Download your data:** **Settings → Account → Download my data** [CONFIRM: exact label]. We email a one-time link that works for 24 hours, for a zip file with your account data (limit: one request per day). Your passwords, sessions, tokens, two-factor secret and recovery codes are never included. Brains are shared spaces, so their memories are not part of this file; you can export notes from the app.
- **On your devices:** the offline copy and settings of Zekra Desktop stay on the computer until you remove them (section 6.4).

## 10. Your rights

Depending on where you live (for example under the EU or UK GDPR, or Egypt's Personal Data Protection Law No. 151 of 2020 [CONFIRM: counsel to confirm the laws to name]), you can ask to access your data, correct it, delete it, receive a copy, restrict or object to some uses, and withdraw consent you gave. Most of these are available in the app (Settings → Account); for the rest write to info@3x1.io. If you are not satisfied, you can complain to the data protection authority where you live [CONFIRM: the Egyptian Personal Data Protection Centre].

## 11. Security

Data travels over encrypted connections. Passwords are stored as one-way hashes. Vault secrets are encrypted with AES-256-GCM. Two-factor sign-in is available, access tokens can be revoked at any time, and sensitive actions are rate-limited. No system is perfectly secure. If a breach affects you, we will tell you and the authorities as the law requires.

## 12. Children

Zekra is not for children under [CONFIRM: 16, the same age as the website policy]. If you believe a child gave us data, write to info@3x1.io and we will delete it.

## 13. The Zekra website

The website uses a few cookies: a visitor id for the chat, an administrators-only session cookie, and your language and theme choices. Google Analytics or Tag Manager (aggregate traffic and approximate location) are used only if switched on, and you can block them. Newsletter records are kept while you are subscribed; unsubscribing marks the record, and you can ask us to delete it. Messages from the contact form and chat are kept as conversation records and can be removed on request.

## 14. Changes to this policy

We update this policy when Zekra changes. The date at the top shows the last important change, and we notify you of material changes by email or in the app [CONFIRM].

## 15. Contact

Fady Mondy · Heliopolis, Cairo, Egypt · info@3x1.io · +20 120 786 0084.
