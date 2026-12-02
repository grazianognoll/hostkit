const groups = ["abcdefghijkmnopqrstuvwxyz", "ABCDEFGHJKLMNPQRSTUVWXYZ", "23456789", "!@#$%^&*_-+"];
const alphabet = groups.join("");

export function generatePassword(length = 24) {
  if (!Number.isInteger(length) || length < 12 || length > 256) throw new RangeError("Use 12–256 characters.");
  const random = new Uint32Array(1);
  function pick(size) {
    const limit = 2 ** 32 - (2 ** 32 % size);
    do { globalThis.crypto.getRandomValues(random); } while (random[0] >= limit);
    return random[0] % size;
  }
  const characters = groups.map((group) => group[pick(group.length)]);
  while (characters.length < length) characters.push(alphabet[pick(alphabet.length)]);
  for (let index = characters.length - 1; index > 0; index--) {
    const other = pick(index + 1);
    [characters[index], characters[other]] = [characters[other], characters[index]];
  }
  return characters.join("");
}

export function passwordStrength(value) {
  if (!value) return "Empty";
  const variety = [/[a-z]/, /[A-Z]/, /\d/, /[^a-zA-Z\d]/].filter((pattern) => pattern.test(value)).length;
  if (value.length >= 16 && new Set(value).size >= 8 && variety >= 3) return "Strong";
  if (value.length >= 12 && new Set(value).size >= 6) return "Fair";
  return "Weak";
}

export function passwordError(password, confirmation) {
  if (password.length < 8) return "Use at least 8 characters.";
  return password === confirmation ? "" : "Passwords do not match.";
}
