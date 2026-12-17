const digits = "0123456789ABCDEFGHJKMNPQRSTVWXYZ";

/** An id with the time, as the Hub makes them. */
export function ulid(now: number, random: Uint8Array = crypto.getRandomValues(new Uint8Array(16))): string {
  let time = "";
  for (let i = 0; i < 10; i++, now = Math.floor(now / 32)) time = digits[now % 32] + time;
  return time + Array.from(random, (byte) => digits[byte % 32]).join("");
}
