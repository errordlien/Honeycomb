const crockford = '0123456789ABCDEFGHJKMNPQRSTVWXYZ';

/** A ULID (time + randomness, Crockford base32), as MAS wants for provider IDs. */
export function ulid(): string {
  let t = Date.now();
  let time = '';
  for (let i = 0; i < 10; i++) {
    time = crockford[t % 32] + time;
    t = Math.floor(t / 32);
  }
  const rnd = crypto.getRandomValues(new Uint8Array(16));
  let rand = '';
  for (let i = 0; i < 16; i++) rand += crockford[rnd[i] % 32];
  return time + rand;
}
