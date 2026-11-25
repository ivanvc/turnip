package lock

// compareAndSetScript writes a Lock only if Redis still holds exactly the
// value the caller read, and on admission writes the Operation Record in
// the same step.
//
// Comparing the whole value, rather than chosen fields, is what lets the
// transition table and every other decision stay in Go: the caller reads
// the Lock, decides, and writes back under the value it read; a writer
// that moved the Lock in between is reported rather than overwritten, and
// the caller re-reads and decides again. Creating a Lock is the same
// script with "" as the value read, so SET NX is not needed; a field
// added to the Lock is guarded without touching this script.
//
// Writing the record here, beside the running Operation, means the Lock
// never names an Operation whose record does not exist yet.
//
// KEYS[1] = "lock:{projectKey}"
// KEYS[2] = the Operation Record's key, present only when admitting
// ARGV[1] = the Lock's value as read ("" when it was absent)
// ARGV[2] = its new value ("" deletes it)
// ARGV[3] = the Operation Record; ARGV[4] = its TTL in milliseconds
//
// Returns 1 when written, 0 when the Lock changed since it was read.
const compareAndSetScript = `
local current = redis.call('GET', KEYS[1]) or ''
if current ~= ARGV[1] then
  return 0
end
if ARGV[2] == '' then
  redis.call('DEL', KEYS[1])
else
  redis.call('SET', KEYS[1], ARGV[2])
end
if KEYS[2] then
  redis.call('SET', KEYS[2], ARGV[3], 'PX', ARGV[4])
end
return 1
`
