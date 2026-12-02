/**
 * Manually reset the password for an existing account (e.g. the admin user).
 * Runs against the local DATABASE_PATH and hashes the new password with the
 * same hasher Better Auth uses on creation, so sign-in keeps working.
 * Usage:
 *   pnpm run reset-password                 # list accounts and pick one
 *   pnpm run reset-password -- <username>   # reset a known account directly
 */
import 'dotenv/config';
import { db, sqlite } from '../server/db/client.js';
import { user, account, session } from '../server/auth/auth-schema.js';
import { eq, and, gt } from 'drizzle-orm';
import { hashPassword, verifyPassword } from 'better-auth/crypto';

const USERNAME_PATTERN = /^[A-Za-z0-9_.]{3,30}$/;

function normalizeUsername(value: string): string {
  const username = value.trim().toLowerCase();
  if (!USERNAME_PATTERN.test(username)) {
    throw new Error('Username must be 3–30 letters, numbers, underscores, or dots');
  }
  return username;
}

/** Read one line from an interactive terminal; `hidden` keeps passwords off screen. */
function ask(prompt: string, { hidden = false } = {}): Promise<string> {
  return new Promise((resolve, reject) => {
    if (!process.stdin.isTTY || !process.stdin.setRawMode) {
      reject(new Error('Run this command in an interactive terminal'));
      return;
    }
    let answer = '';
    process.stdout.write(prompt);
    const restore = () => {
      process.stdin.off('data', onData);
      process.stdin.setRawMode(false);
      process.stdin.pause();
      process.stdout.write('\n');
    };
    const onData = (buffer: Buffer) => {
      for (const value of buffer.toString('utf8')) {
        if (value === '\u0003') { restore(); reject(new Error('Cancelled')); return; }
        if (value === '\r' || value === '\n') { restore(); resolve(answer); return; }
        if (value === '\u007f' || value === '\b') {
          if (answer && !hidden) process.stdout.write('\b \b');
          answer = answer.slice(0, -1);
        } else if (value !== '\u001b') {
          answer += value;
          if (!hidden) process.stdout.write(value);
        }
      }
    };
    process.stdin.setRawMode(true);
    process.stdin.resume();
    process.stdin.on('data', onData);
  });
}

type Account = typeof user.$inferSelect;

/** List every account, flag the ones with an active session, and let the operator pick one. */
async function pickAccount(): Promise<Account> {
  const users = await db.select().from(user).orderBy(user.username);
  if (!users.length) throw new Error('No accounts exist yet. Create the owner with pnpm run owner:create.');
  const active = await db.selectDistinct({ userId: session.userId }).from(session)
    .where(gt(session.expiresAt, new Date()));
  const signedIn = new Set(active.map((row) => row.userId));

  console.info('\nAccounts:');
  const width = String(users.length).length;
  users.forEach((entry, index) => {
    const marker = signedIn.has(entry.id) ? '  (signed in)' : '';
    console.info(`  ${String(index + 1).padStart(width)}. ${entry.username ?? '(no username)'}  <${entry.email}>${marker}`);
  });
  console.info('');

  const choice = (await ask(`Pick an account [1-${users.length}]: `)).trim();
  const number = Number(choice);
  if (!Number.isInteger(number) || number < 1 || number > users.length) {
    throw new Error(`"${choice}" is not a number from the list; nothing changed.`);
  }
  return users[number - 1];
}

async function main() {
  const [usernameArg] = process.argv.slice(2);
  let target: Account;
  if (usernameArg) {
    const username = normalizeUsername(usernameArg);
    const [existing] = await db.select().from(user).where(eq(user.username, username)).limit(1);
    if (!existing) throw new Error(`No user with username "${username}".`);
    target = existing;
  } else {
    target = await pickAccount();
  }
  const label = target.username ?? target.email;

  const answer = await ask(`Change the password for "${label}" and sign them out everywhere? [y/N] `);
  if (answer.trim().toLowerCase() !== 'y') throw new Error('Aborted; nothing changed.');

  const password = await ask('New password (12–128 characters): ', { hidden: true });
  if (password.length < 12 || password.length > 128) {
    throw new Error('Password must be between 12 and 128 characters; nothing changed.');
  }
  const repeat = await ask('Type it again: ', { hidden: true });
  if (repeat !== password) throw new Error('Passwords do not match; nothing changed.');

  const hash = await hashPassword(password);
  const valid = await verifyPassword({ hash, password });
  if (!valid) throw new Error('Hash verification failed; refusing to write an unhashable password');

  const rows = await db.update(account).set({ password: hash })
    .where(and(eq(account.userId, target.id), eq(account.providerId, 'credential')))
    .execute();
  if (!rows.changes) {
    throw new Error('No credential account found for this user; nothing was changed.');
  }

  await db.delete(session).where(eq(session.userId, target.id));

  console.info(`Reset password for "${label}". Existing sessions were invalidated; sign in again with the new password.`);
}

main().catch((error) => {
  console.error(error instanceof Error ? error.message : error);
  process.exitCode = 1;
}).finally(() => sqlite.close());
