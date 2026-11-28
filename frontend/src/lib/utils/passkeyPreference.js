/**
 * Remembers whether this browser has completed a passkey sign-in here.
 *
 * The flag only reorders the login dialog's passkey call to action: browsers
 * that have used a passkey keep it above the password form, while browsers
 * that have not get the quieter secondary slot. It never decides whether
 * passkeys are offered — that comes from the server's auth policy status.
 */
const STORAGE_KEY = 'windshift.passkey-signin';

export function hasUsedPasskeySignIn() {
  try {
    return window.localStorage.getItem(STORAGE_KEY) !== null;
  } catch {
    // Storage-disabled browsers keep the default (password-first) order.
    return false;
  }
}

export function rememberPasskeySignIn() {
  try {
    window.localStorage.setItem(STORAGE_KEY, String(Date.now()));
  } catch {
    // Nothing to do: the order simply stays password-first next time.
  }
}
