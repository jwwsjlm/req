"""Run with Python and z3-solver. Each proof checks that its premise is satisfiable."""
from z3 import (And, Array, BitVecs, Bool, Bools, Concat, Const, Contains, If, Implies,
                Int, Ints, IntSort, Length, LShR, Not, Or, SeqSort, Solver, Store,
                Strings, sat, unsat)

I31 = 2**31 - 1
I63 = 2**63 - 1
proofs, witnesses = set(), set()


def check(label, assumptions, claim, *, example=False):
    if label in proofs or label in witnesses:
        raise ValueError(f"duplicate case {label}")
    s = Solver()
    s.set(timeout=15000)
    s.add(assumptions)
    if s.check() != sat:
        raise RuntimeError(f"{label} has an empty or undecided domain")
    s.add(Not(claim))
    result = s.check()
    if result != (sat if example else unsat):
        detail = s.model() if result == sat else s.reason_unknown()
        raise RuntimeError(f"{label} {result} {detail}")
    (witnesses if example else proofs).add(label)
    print(label, "counterexample " + str(s.model()) if example else "proved")


# A committed middleware prefix stops at the first failure.
index, passed, length = Ints("index passed length")
success = Bool("success")
proceed = And(passed == index, success)
passed2 = If(proceed, passed + 1, passed)
check("P04/prefix", And(0 <= passed, passed <= index, index < length),
      And(passed2 <= index + 1, (passed2 == length) == And(proceed, index + 1 == length),
          Implies(passed < index, passed2 == passed)))

# P05-P08. One iteration, with a fixed nonnegative retry budget.
k, budget, sent = Ints("k budget sent")
check("P05/step", And(0 <= sent, sent <= k, k >= 0, k < budget, budget <= I63),
      And(k + 1 <= budget, sent + 1 <= k + 1))
check("P05/exit", And(0 <= sent, sent <= k, k >= 0, k <= budget),
      sent + 1 <= budget + 1)
base, cap, shift = BitVecs("base cap shift", 64)
delay = If(base <= LShR(cap, shift), base << shift, cap)
check("P06/shift", And(base > 0, cap > 0, shift >= 0),
      And(delay > 0, delay <= cap, Implies(shift >= 63, delay == cap)))
d, jitter = Ints("d jitter")
h = d / 2
wait = If(d == 1, d, h + jitter)
check("P06/jitter", And(d >= 1, d <= I63, jitter >= 0, Or(d == 1, jitter < h)),
      And(Implies(d != 1, h > 0), wait >= 1, wait <= d))
check("X2/old", d == 1, h > 0, example=True)
first_err, wait_err = Ints("first_err wait_err")
reported = If(first_err == 0, wait_err, first_err)
check("X4/current", And(first_err > 0, wait_err > 0, wait_err != first_err),
      reported == wait_err, example=True)
called, applied = Bools("called applied")
local, shared, entries = Ints("local shared entries")
added = If(And(called, Not(applied)), shared, 0)
check("P08/common", And(local >= 0, shared >= 0, entries == local + If(applied, shared, 0)),
      entries + added == local + If(Or(applied, called), shared, 0))
check("X1/old", And(applied, called, shared > 0, entries == local + shared, local >= 0),
      entries + shared == local + shared, example=True)
via, redirects = Ints("via redirects")
check("P10/step", And(via == redirects + 1, redirects >= 0, via < budget),
      And(redirects + 1 <= budget - 1, via + 1 <= budget))

# P12. Induction on reads, including exact-limit probe, sticky error and empty read.
limit, pos, left, size, n = Ints("limit pos left size n")
failed = Bool("failed")
ask = If(Or(failed, size == 0), 0, If(size - 1 > left, left + 1, size))
deliver = If(n > left, left, n)
domain = And(limit > 0, limit <= I63, left >= 0, pos >= 0, pos + left == limit,
             size >= 0, size <= I63, n >= 0, n <= ask)
check("P12/probe", domain, And(ask >= 0, ask <= size, ask <= left + 1,
      Implies(n > left, n == left + 1)))
check("P12/conservation", domain, And(pos + deliver <= limit, left >= deliver,
      pos + deliver + (left - deliver) == limit, Implies(failed, deliver == 0)))
code, used, cost, maximum = Ints("code used cost maximum")
ok, bad = And(code >= 200, code <= 299), code >= 400
unknown = Or(code < 200, And(code >= 300, code <= 399))
check("P14/status", And(code >= 100, code <= 999),
      If(ok, 1, 0) + If(bad, 1, 0) + If(unknown, 1, 0) == 1)
check("P16,P47/byte-budget", And(used >= 0, cost >= 0, maximum <= I63, used <= maximum,
      cost <= maximum - used), And(used + cost <= maximum, used + cost >= used))
files, overhead = BitVecs("files overhead", 64)
fits = overhead <= I63 - files
check("P16/length", And(files >= 0, overhead >= 0),
      And((files + overhead >= 0) == fits, Implies(fits, files + overhead >= files)))
check("X18/old", And(files == I63, overhead > 0), files + overhead >= 0, example=True)

# P18. Euclidean division of total-1 by size with quotient q and remainder r.
total, chunk, q, r, i, j = Ints("total chunk q r i j")
parts = And(total >= 1, total <= I63, chunk >= 1, chunk <= I63,
            q >= 0, r >= 0, r < chunk, total - 1 == q * chunk + r)
start = i * chunk
stop = start + If(chunk < total - start, chunk, total - start)
valid = And(parts, i >= 0, i <= q)
check("P18/count", parts, And(q + 1 >= 1, q + 1 <= total, q * chunk < total,
      (q + 1) * chunk >= total))
check("P18/bounds", valid, And(start >= 0, start < stop, stop <= total, stop <= I63))
check("P18/cover", valid, And(Implies(i == 0, start == 0),
      Implies(i == q, stop == total), Implies(i < q, stop == (i + 1) * chunk)))
check("P18/disjoint", And(valid, i < j, j <= q), stop <= j * chunk)
check("X6/old", And(parts, q > 0), (q + 1) * total == total, example=True)
workers, done, active = Ints("workers done active")
dispatch = Bool("dispatch")
delta = If(dispatch, 1, -1)
done2 = done + If(dispatch, 0, 1)
check("P19/workers", And(workers > 0, done >= 0, active >= 0, active <= workers,
      done + active <= total, If(dispatch, And(active < workers, done + active < total), active > 0)),
      And(active + delta >= 0, active + delta <= workers, done2 + active + delta <= total,
          Implies(done2 == total, active + delta == 0)))

# P21-P25. Replay and single-owner transitions under their respective locks.
reused, empty, rewind, safe, written, readerr = Bools("reused empty rewind safe written readerr")
retry = And(reused, If(written, And(safe, Or(empty, rewind), readerr), Or(empty, rewind)))
check("P21/retry", retry, And(Or(empty, rewind), Implies(written, And(safe, readerr))))
finished, delivery, cancel = Bools("finished delivery cancel")
win = And(Not(finished), delivery)
terminal = Or(finished, delivery, cancel)
check("P22/delivery", True, And(Implies(win, terminal),
      Implies(finished, And(terminal, Not(win))), Implies(cancel, terminal)))
acquire, handoff = Bools("acquire handoff")
slots = If(acquire, If(active < maximum, active + 1, active), If(handoff, active, active - 1))
check("P23/capacity", And(active >= 0, active <= maximum, maximum > 0, Or(acquire, active > 0)),
      And(slots >= 0, slots <= maximum, Implies(And(Not(acquire), handoff), slots == active)))
closed, notified, close, eof = Bools("closed notified close eof")
signal = And(Not(closed), Not(notified), Or(close, eof))
check("P25/body", Implies(closed, notified),
      And(Implies(Or(closed, close), Or(notified, signal)), Not(And(notified, signal))))
wire_len, ahead, consumed = Ints("wire_len ahead consumed")
check("P28/read-ahead", And(wire_len >= 0, ahead >= 0, consumed >= 0, consumed + ahead == wire_len),
      And(wire_len - ahead == consumed, consumed <= wire_len))

# P31, P33, P36, P41. One serialized operation on a shared key or edge.
current, completed_id = Ints("current completed_id")


def remove(match):
    return If(match, 0, current)


distinct = And(current > 0, completed_id > 0, current != completed_id)
check("P31,P41/replace", distinct, remove(current == completed_id) == current)
check("X17/old", distinct, remove(current != 0) == current, example=True)
row, col, target, add = Bools("row col target add")
row2 = If(add, Or(row, target), And(row, Not(target)))
col2 = If(target, add, col)
check("P33/edge", row == col, And(row2 == col2, Implies(Not(target), row2 == row)))
first, offset = Ints("first offset")
initial = If(Or(first == 0, first > I31), 1, first + 1 - first % 2)
stream = initial + 2 * offset
check("P36/id", And(first >= 0, first <= 2**32 - 1, offset >= 0, stream <= I31),
      And(initial >= 1, initial <= I31, stream % 2 == 1, Implies(offset > 0, stream > initial)))
check("P36/normalize", And(first >= 0, first <= 2**32 - 1),
      And(initial > 0, initial <= I31, initial % 2 == 1, Implies(first > I31, initial == 1)))
next_id, queued = Ints("next_id queued")
check("P36/final-id", And(next_id >= 1, next_id % 2 == 1, queued >= 0, next_id + 2 * queued <= I31),
      And(next_id + 2 <= 2**32 - 1, Implies(next_id == I31, queued == 0),
          Implies(queued > 0, next_id + 2 + 2 * (queued - 1) <= I31)))
check("X19/old", first == I31, initial < I31, example=True)
reserved, refs = Ints("reserved refs")
released = Bool("released")
after = If(And(released, reserved > 0), reserved - 1, reserved)
cleanup = If(And(Not(released), after > 0), after - 1, after)
check("P36/reservation", reserved >= 0, cleanup == If(reserved == 0, 0, reserved - 1))
check("X8/old", And(released, reserved == 2), after - 1 == reserved - 1, example=True)
success, canceled = Bools("success canceled")
acquired = And(success, Not(canceled))
waiting = refs + 1 - If(acquired, 0, 1)
check("P41/lease", And(refs >= 0, refs < I63),
      And(waiting >= 0, waiting - If(acquired, 1, 0) == refs))
check("X10/old", And(canceled, refs == 0), waiting + 1 == refs, example=True)

# P38. The two debits are atomic. Unsent credit is part of the total.
a, b, u, count = Ints("a b unsent count")
fits = And(count <= a, count <= b)
take = If(fits, count, 0)
check("P38/debit", And(a >= 0, b >= 0, count >= 0), And(a - take >= 0, b - take >= 0,
      (a - take) - (b - take) == a - b, Implies(Not(fits), take == 0)))
pending = u + count
update = If(And(pending < 4096, pending < a), 0, pending)
check("P38/refund", And(a >= 0, u >= 0, count >= 0, a + u + count <= I31),
      And(a + update <= I31, pending - update >= 0, pending - update < 4096,
          (a + update) + (pending - update) == a + u + count))
x, y = BitVecs("x y", 32)
accepted = ((x + y > y) == (x > 0))
overflow = Or(And(x >= 0, y >= 0, x + y < 0), And(x < 0, y < 0, x + y >= 0))
check("P38/int32", True, accepted == Not(overflow))
frame, declared = BitVecs("frame declared", 64)
bound = If(frame < 524288, frame, 524288)
scratch = If(And(declared >= 0, declared < bound), declared + 1, bound)
check("P38/scratch", And(frame > 0, declared >= -1),
      And(scratch >= 1, scratch <= bound, Implies(declared >= bound, scratch == bound)))
check("X20/old", And(declared == I63, frame == 16384),
      If(declared + 1 < bound, declared + 1, bound) == bound, example=True)
ordinary, forced = Bools("ordinary forced")
visible = If(forced, 2, If(ordinary, 1, 0))
check("X9/current", And(ordinary, forced), visible == 1, example=True)

retried, rejected, unopened = Bools("retried rejected unopened")
again = And(Not(retried), Not(canceled), Or(unopened, And(rejected, Or(empty, rewind))))
check("P42/retry", True, And(Implies(again, Not(canceled)), Implies(retried, Not(again)),
      Implies(And(Not(unopened), again), And(rejected, Or(empty, rewind)))))
id_limit, goaway = Ints("id_limit goaway")
check("P44/goaway", And(id_limit >= 0, goaway >= 0, goaway % 4 == 0,
      goaway <= id_limit, i >= 0, 4 * i >= id_limit), 4 * i >= goaway)
valid_limit = Or(id_limit == -1, And(id_limit >= 0, id_limit % 4 == 0))
accept_id = And(goaway % 4 == 0, Or(id_limit == -1, goaway <= id_limit))
next_limit = If(accept_id, goaway, id_limit)
check("P44/control", And(valid_limit, goaway >= 0, goaway < 2**62),
      And(Implies(id_limit >= 0, And(next_limit >= 0, next_limit <= id_limit)),
          Implies(next_limit != -1, next_limit % 4 == 0),
          Implies(next_limit == -1, And(id_limit == -1, goaway % 4 != 0))))

# P45, P46, P49, P51. Termination and stream bookkeeping.
send, recv, which = Bools("send recv which")
clear = And(Not(And(send, recv)), If(which, recv, send))
both = And(Or(send, which), Or(recv, Not(which)))
check("P45/clear", True, And(Or(clear, And(send, recv)) == both,
      Not(And(clear, send, recv))))
enqueue, closed = Bools("enqueue closed")
size2 = If(enqueue, If(Or(closed, size >= 32), size, size + 1), If(size > 0, size - 1, size))
check("P45/queue", And(size >= 0, size <= 32), And(size2 >= 0, size2 <= 32))
ident = 4 * first
check("P46/id", And(first >= 0, first <= 2**60 - 1),
      And(ident >= 0, ident < 2**62, ident % 4 == 0, ident / 4 == first))
frame_left = Int("frame_left")
check("P48/data", And(pos >= 0, left >= 0, pos + left == limit, frame_left >= 0,
      size >= 0, n >= 0, n <= size, n <= left, n <= frame_left),
      And(pos + n <= limit, frame_left - n >= 0, pos + n + (left - n) == limit))
# The byte counter resets only after a complete skipped extension frame.
header_bytes, payload_bytes, seen = Ints("header_bytes payload_bytes seen")
frame_size = header_bytes + payload_bytes
partial = And(0 < seen, seen < frame_size)
counted = If(seen == frame_size, 0, If(seen < header_bytes, seen, header_bytes))
frame_domain = And(2 <= header_bytes, header_bytes <= 16, 0 <= payload_bytes,
                   payload_bytes < 2**62, 0 <= seen, seen <= frame_size)
check("P48/extension-eof", frame_domain,
      And((counted != 0) == partial, counted >= 0, counted <= 16, frame_size <= I63))
check("X49/old", And(frame_domain, seen == 1), Not(partial), example=True)


def check_frame_io():
    # qlog stores sizes as machine ints. Both varints count towards the length.
    for bits, max_int in [(32, I31), (64, I63)]:
        fits = payload_bytes <= max_int - header_bytes
        logged = If(fits, header_bytes + payload_bytes, -1)
        check(f"P52/frame-size-{bits}", frame_domain,
              And((logged < 0) == (frame_size > max_int), logged <= max_int,
                  Implies(logged >= 0, logged - header_bytes == payload_bytes)))
    check("X52/old", And(frame_domain, payload_bytes > 0), header_bytes == frame_size, example=True)
    kind = Int("frame_type")
    reserved = Or(kind == 2, kind == 6, kind == 8, kind == 9)
    parser_closes = If(reserved, 1, 0)
    control_closes = If(reserved, 0, 1)
    check("P44/frame-error", And(kind >= 0, kind < 2**62), parser_closes + control_closes == 1)
    check("X53/old", reserved, parser_closes + 1 == 1, example=True)
    write_failed = Bool("frame_write_failed")
    written = Int("frame_written")
    write_domain = And(frame_domain, 0 <= written, written <= frame_size)
    write_result = If(write_failed, 1, If(written != frame_size, 2, 0))
    check("P47/sent", write_domain, And((write_result == 0) ==
          And(Not(write_failed), written == frame_size), Implies(write_failed, write_result == 1)))
    check("X54/old", And(write_domain, Not(write_failed), written == frame_size - 1),
          written == frame_size, example=True)


check_frame_io()
key, value = Ints("key value")
seen = Bool("seen")
flag = Or(key == 8, key == 51)


def accept(known):
    return And(Not(known), Or(Not(flag), value <= 1))


allow = accept(seen)
check("P49/unique", And(value >= 0, key >= 0),
      And(Not(And(allow, accept(Or(allow, seen)))),
          Implies(And(allow, flag), Or(value == 0, value == 1))))


def width(v):
    return If(v < 64, 1, If(v < 16384, 2, If(v < 2**30, 4, 8)))


encoded = And(key >= 0, key < 2**62, value >= 0, value < 2**62)
# Received varints need not use their minimal widths.
kw, vw = Ints("kw vw")
entry = kw + vw
check("P49/progress", And(encoded, width(key) <= kw, kw <= 8, width(value) <= vw,
      vw <= 8, left >= entry, left <= 8192),
      And(left - entry < left, left - entry >= 0, left - entry <= 8190))
dg, ext = Bools("dg ext")
extra = width(key) + width(value)
section = Int("section")
flags = If(dg, 2, 0) + If(ext, 2, 0)
declared_size = 1 + width(section) + used + extra + flags
emitted_size = width(6) + width(section) + flags + pos + width(key) + width(value)
check("P50/settings", And(encoded, pos >= 0, pos == used, 0 <= section, section < 2**62),
      And(emitted_size == declared_size, emitted_size - used >= 4, emitted_size - used <= 29))
logged = If(seen, If(value == 1, 1, 0), -1)
check("P52/tristate", And(value >= 0, value <= 1),
      And((logged == -1) == Not(seen), Implies(seen, logged == value)))
already = If(closed, 1, 0)
check("P51/once", True, already + If(And(close, Not(closed)), 1, 0) == If(Or(close, closed), 1, 0))

running = Bool("running")
offer = And(enqueue, Not(closed), size < 20)
remove_task = And(Not(enqueue), running, size > 0)
depth = size + If(offer, 1, 0) - If(remove_task, 1, 0)
running2 = Or(offer, And(running, Or(enqueue, size > 0)))
check("P60/worker", And(size >= 0, size <= 20, Implies(size > 0, running)),
      And(depth >= 0, depth <= 20, Implies(depth > 0, running2),
          Implies(closed, depth <= size), Implies(Not(running2), depth == 0)))

# P65 and P66. The maximum of each nonempty prefix is attained, ties choose the last.
best, item, previous = Ints("best item previous")
best2 = If(item >= best, item, best)
winner = If(item >= best, index, i)
check("P65,P66/prefix", And(0 <= previous, previous <= best, item >= 0, i >= 0, i < index),
      And(best2 >= previous, best2 >= item, Or(best2 == best, best2 == item),
          (winner == index) == (item == best2), Implies(item < best2, winner == i)))
check("P65,P66/pages", total >= 0, And(total / 100 * 100 <= total,
      (total / 100 + 1) * 100 > total, total % 100 < 100))

# One symbolic heap covers every choice of slots. A clone has a fresh outer
# slot, but the proof deliberately says nothing about objects behind its values.
heap = Array("heap", IntSort(), IntSort())
src, dst, updated = Ints("src dst updated")
snapshot = Store(heap, dst, heap[src])
modified = Store(snapshot, dst, updated)
check("P01,P02/clone", src != dst, And(snapshot[dst] == heap[src],
      modified[src] == heap[src], modified[dst] == updated))


def check_values():
    # Go evaluates the source slice of a variadic append before writing its result.
    sequence = SeqSort(IntSort())
    prefix, incoming = Const("prefix", sequence), Const("incoming", sequence)
    merged = Concat(prefix, incoming)
    j = Int("output_index")
    check("P08/append", And(0 <= j, j < Length(merged), Length(merged) <= I63),
          And(Length(merged) == Length(prefix) + Length(incoming),
              merged[j] == If(j < Length(prefix), prefix[j], incoming[j - Length(prefix)])))
    # dst = buf[:1], src = buf[:3]. The old loop overwrote src[1] before reading it.
    first = Store(heap, 1, heap[0])
    scalar = Store(first, 2, first[1])
    bulk = Store(Store(first, 2, heap[1]), 3, heap[2])
    check("P08/overlap", True, And(bulk[0] == heap[0], bulk[1] == heap[0],
          bulk[2] == heap[1], bulk[3] == heap[2]))
    check("X55/old", heap[0] != heap[1], scalar[2] == heap[1], example=True)
    # An externally installed second key can still point into the same tail.
    check("X56/current", updated != heap[1], Store(heap, 1, updated)[1] == heap[1], example=True)


check_values()
check("P03/error", And(first_err >= 0, wait_err >= 0),
      And((reported == 0) == And(first_err == 0, wait_err == 0),
          Implies(first_err != 0, reported == first_err)))
url, param = Strings("url param")
check("P08/no-template", Not(Contains(url, "{")), Not(Contains(url, "{" + param + "}")))
body_once, file_once, replace_body = Bools("body_once file_once replace_body")
guard = Or(file_once, And(body_once, Not(replace_body)))
check("P09/replay", True, And(Implies(file_once, guard),
      Implies(replace_body, guard == file_once), Implies(Not(guard), Not(file_once))))

# Success with a nil slice is an observable state distinct from "unread".
cached, nil_slice, read_error = Bools("cached nil_slice read_error")
read = And(Not(cached), Not(failed))
calls = If(read, 1, 0)
failed2 = Or(failed, And(read, read_error))
cached2 = Or(cached, read)
again = And(Not(cached2), Not(failed2))
check("P13/cache", True, And(calls + If(again, 1, 0) <= 1, Implies(read_error, Not(again))))
old_cache = Or(cached, And(read, Not(nil_slice)))
check("X33/old", read, calls + If(Or(old_cache, failed2), 0, 1) <= 1, example=True)
sniff = And(0 <= n, n <= 512, n <= size, Implies(eof, n == size))
check("P15/prefix", sniff, And(n + If(eof, 0, size - n) == size, n <= size))

# Download callbacks. A repeated zero-byte EOF cannot repeat the last notification.
due = Bool("due")
notify = Or(And(n == 0, eof, pos > sent), And(n > 0, Or(eof, due)))
last = If(notify, pos + n, sent)
check("P17/progress", And(sent >= 0, sent <= pos, n >= 0, pos + n <= I63),
      And(last >= sent, last <= pos + n, Implies(notify, last > sent),
          Implies(eof, last == pos + n)))
copy_err, close_err = Ints("copy_err close_err")
outcome = If(copy_err == 0, close_err, copy_err)
check("P17/flush", True, And((outcome == 0) == And(copy_err == 0, close_err == 0),
      Implies(copy_err != 0, outcome == copy_err)))
check("X34/old", True, (copy_err == 0) == And(copy_err == 0, close_err == 0), example=True)

# Only the proxy branch may open CONNECT. A tunnel cannot be reused for
# another proxy at the same origin, or as a direct connection.
proxy, force2, must1, https = Bools("proxy force2 must1 https")
use_direct_h2 = And(https, Not(proxy), Not(must1), force2)
check("P20/route", And(https, force2, Not(must1)), use_direct_h2 == Not(proxy))
check("X31/old", https, Implies(And(https, force2), Not(proxy)), example=True)
host, via1, via2 = Strings("host via1 via2")
tunnel = host + "\0" + via1
check("P20/pool", via1 != via2, And(tunnel != host, tunnel != host + "\0" + via2))
delivered, eligible = Bools("delivered eligible")
offer_idle = And(eligible, Not(delivered), active < maximum)
retired = Or(Not(eligible), And(Not(delivered), active >= maximum))
check("P24/put", And(Implies(delivered, eligible), 0 <= active, active <= maximum),
      And(If(delivered, 1, 0) + If(offer_idle, 1, 0) + If(retired, 1, 0) == 1,
          active + If(offer_idle, 1, 0) <= maximum))
provisional = And(code >= 100, code <= 199, code != 101)
step = count + If(provisional, 1, 0)
check("P26,P43/1xx", And(count >= 0, count <= 5),
      And((step > 5) == And(provisional, count == 5), Implies(code == 101, step == count)))
fallback, replay_ok, cause, alt = Bools("fallback replay_ok cause alt")
do_fallback = And(https, fallback, Or(empty, replay_ok), Not(cause))
forced_after = And(forced, Not(do_fallback))
alt_after = And(alt, Not(do_fallback))
check("P32/fallback", do_fallback, And(Not(Or(forced_after, alt_after)),
      Implies(Not(empty), replay_ok), Not(cause)))

# Dial, body ownership, buffer balance and frame fragmentation.
dialing, start_dial, complete = Bools("dialing start_dial complete")
new_dial = And(start_dial, Not(dialing))
registered = If(dialing, 1, 0) + If(new_dial, 1, 0) - If(complete, 1, 0)
check("P34/singleflight", Implies(complete, dialing),
      And(registered >= 0, registered <= 1, Implies(complete, registered == 0)))
cache_only = Bool("cache_only")
can_return_body = And(unopened, Or(cache_only, And(k <= 6, Not(rewind))))
start_close = And(Not(can_return_body), Not(closed))
owner = If(closed, 1, 0) + If(start_close, 1, 0) + If(can_return_body, 1, 0)
check("P35,P37/owner", And(k >= 0, k <= 7, Implies(unopened, Not(closed))),
      And(owner == 1, Implies(And(can_return_body, Not(cache_only)), And(k + 1 <= 7, Not(rewind)))))
check("X28/old", And(k == 0, Not(cache_only), Not(closed)),
      If(Not(closed), 1, 0) + If(can_return_body, 1, 0) <= 1, example=True)
available = pos + n - consumed
check("P39/bytes", And(0 <= pos, n >= 0, 0 <= consumed, consumed <= pos + n, pos + n <= I63),
      And(available >= 0, available + consumed == pos + n))
part = If(left <= maximum, left, maximum)
check("P40/fragments", And(pos >= 0, maximum > 0, left > 0, pos + left == total),
      And(part > 0, part <= maximum, left - part >= 0, left - part < left,
          pos + part + (left - part) == total, (part == left) == (left <= maximum)))

# Finite upload with a known length, successful reads and writes.
copied = If(total < limit, total, limit)
probed = copied + If(total > copied, 1, 0)
check("P43/upload", And(total >= 0, limit >= 0, limit <= I63),
      And(copied <= limit, probed <= limit + 1, probed <= total,
          And(copied == limit, probed == copied) == (total == limit)))
check("X27/old", And(limit >= 0, total >= 0), total <= limit + 1, example=True)
predicted, allocated = Ints("predicted allocated")
ids = And(predicted >= 0, allocated >= 0, goaway >= 0, predicted % 4 == 0,
          allocated % 4 == 0, goaway % 4 == 0, allocated < 2**62, predicted <= 2**62)
highwater = If(predicted > allocated + 4, predicted, allocated + 4)
check("P44/open", ids, And(highwater >= predicted, highwater > allocated,
      highwater <= 2**62, Implies(allocated >= goaway, highwater >= goaway)))
check("X30/old", And(ids, predicted < goaway, allocated > predicted),
      allocated < goaway, example=True)

# For a one-way, unbuffered handoff the caller cannot receive a late result.
published, ok_hook, late = Bools("published ok_hook late")
returned = And(published, ok_hook, Not(late))
closed_by_caller = And(published, Or(Not(ok_hook), late))
closed_by_sender = Not(published)
check("P57/hook", True, If(returned, 1, 0) + If(closed_by_caller, 1, 0) +
      If(closed_by_sender, 1, 0) == 1)
enabled, prefer_h2, proxy_leg = Bools("enabled prefer_h2 proxy_leg")
old_choice = And(enabled, prefer_h2)
choice = And(old_choice, Not(must1), Not(proxy_leg))
check("P57/alpn", True, And(Implies(Or(proxy_leg, must1), Not(choice)),
      Implies(And(Not(proxy_leg), Not(must1)), choice == old_choice)))
check("X29/old", must1, Not(old_choice), example=True)
check("X32/old", proxy_leg, Not(old_choice), example=True)

# A decoder has a single reader. The first close takes responsibility for
# cleanup or transfers it to that reader, never to a second close.
reading = Bool("reading")
cleanup_now = And(close, Not(closed), Not(reading))
cleanup_later = And(close, Not(closed), reading)
check("P59/cleanup", True, And(Not(And(cleanup_now, cleanup_later)),
      Or(cleanup_now, cleanup_later) == And(close, Not(closed))))
char1, char2 = Ints("char1 char2")


def fold(ch):
    return If(And(ch >= 65, ch <= 90), ch + 32, ch)


def case_pair(c, other):
    return And(c >= 65, c <= 90, other == c + 32)


check("P58/ascii", And(char1 >= 0, char1 <= 255, char2 >= 0, char2 <= 255),
      And(fold(fold(char1)) == fold(char1), (fold(char1) == fold(char2)) ==
          Or(char1 == char2, case_pair(char1, char2), case_pair(char2, char1))))
wire_length = If(empty, 0, If(limit == 0, -1, limit))
check("P62/length", And(limit >= -1, limit <= I63), And((wire_length == 0) == empty,
      (wire_length > 0) == And(Not(empty), limit > 0)))

# Drain only the retryable response, never more than the byte budget.
advertised, actual = Ints("advertised actual")
eligible = And(0 <= advertised, advertised <= 2048)
drained = If(eligible, If(actual <= 2048, actual, 2048), 0)
check("P07/drain", And(actual >= 0, advertised >= -1),
      And(0 <= drained, drained <= actual, drained <= 2048,
          Implies(And(actual == advertised, eligible), drained == actual)))
check("X40/old", And(actual >= 0, advertised == 1), If(eligible, actual, 0) <= 2048, example=True)

# Digest retries call the underlying transport, never this same wrapper again.
challenge, parsed = Bools("challenge parsed")
attempts = 1 + If(And(code == 401, challenge, parsed, Or(empty, replay_ok)), 1, 0)
check("P11/challenge", True, And(attempts <= 2, Implies(attempts == 2,
      And(code == 401, Implies(Not(empty), replay_ok)))))
success_target, error_target, decoded = Bools("success_target error_target decoded")
state = Int("state")
target = If(state == 1, success_target, And(state == 2, error_target))
committed = And(code != 204, target, decoded)
got_success = And(committed, state != 2)
got_error = And(committed, state == 2)
check("P14/result", True, And(Not(And(got_success, got_error)),
      got_success == And(code != 204, decoded, state == 1, success_target),
      got_error == And(code != 204, decoded, state == 2, error_target)))

# Final copy: a Writer can return n == len(p) and an error at the same time.
written_all = n == total
output_error = If(copy_err != 0, copy_err, If(written_all, close_err, -1))
check("P19/final", And(0 <= n, n <= total, total > 0),
      And(Implies(copy_err != 0, output_error == copy_err),
          (output_error == 0) == And(written_all, copy_err == 0, close_err == 0)))
check("X39/old", And(0 <= n, n <= total, total > 0, copy_err != 0),
      If(written_all, 0, copy_err) != 0, example=True)
buffered, custom, missing, node = Bools("buffered custom missing node")
flushed = And(buffered, n > 0, copy_err == 0)
output_error = If(flushed, close_err, copy_err)
check("P27/flush", n >= 0, And(Implies(copy_err != 0, output_error == copy_err),
      Implies(And(n == 0, copy_err == 0), output_error == 0),
      Implies(And(buffered, n > 0, close_err != 0), output_error != 0)))
regular = Or(custom, missing, node)
check("P29/fetch", True, And(Implies(custom, regular),
      Not(regular) == And(Not(custom), Not(missing), Not(node))))
clear_host, tls_host = Strings("clear_host tls_host")
check("P30/scheme", Not(Contains(tls_host, "/")), "http://" + clear_host != tls_host)

# If context cancellation wins while waiting for cleanup, a body close
# already started must still finish before the abort is returned.
started, finished, done = Bools("started finished done")
ordered = And(Implies(finished, started), Implies(And(done, started), finished))
old_return = Or(done, canceled)
new_return = Or(done, And(canceled, Or(Not(started), finished)))
safe_return = Or(Not(started), finished)
check("P37/cancel", ordered, Implies(new_return, safe_return))
check("X38/old", ordered, Implies(old_return, safe_return), example=True)

# Both special flags and extension settings occupy at most one slot per ID.
built_in = Or(key == 6, And(key == 8, ext), And(key == 51, dg))
valid_extra = And(encoded, Not(built_in), Or(Not(flag), value <= 1))
check("P50/options", And(key >= 0, value >= 0, valid_extra),
      And(key < 2**62, value < 2**62, key != 6,
          Implies(key == 8, And(Not(ext), value <= 1)),
          Implies(key == 51, And(Not(dg), value <= 1))))
check("X41/old", And(0 <= key, key < 2**64, 0 <= value, value < 2**64),
      encoded, example=True)

# HTTP/3 errors can wrap both kinds. A stream match takes priority.
stream_err, app_err, remote_s, remote_a = Bools("stream_err app_err remote_s remote_a")
s_code, a_code = BitVecs("s_code a_code", 64)
kind = If(stream_err, 1, If(app_err, 2, 0))
out_code, remote = If(kind == 1, s_code, a_code), If(kind == 1, remote_s, remote_a)
check("P53/error", True, And((kind == 0) == Not(Or(stream_err, app_err)),
      Implies(stream_err, And(out_code == s_code, remote == remote_s)),
      Implies(And(Not(stream_err), app_err), And(out_code == a_code, remote == remote_a))))

# One normalized profile header is removed before inserting a new one.
old_key, new_key, other_key = Ints("old_key new_key other_key")
headers = Store(Store(heap, old_key, 0), new_key, updated)
check("P54/reset", And(other_key != old_key, other_key != new_key),
      And(headers[other_key] == heap[other_key], headers[new_key] == updated,
          headers[old_key] == If(old_key == new_key, updated, 0)))

# After SplitHostPort: literals bypass both tables, invalid names win conflicts.
literal, invalid, mapped = Bools("literal invalid mapped")
route = If(literal, 1, If(invalid, -1, If(mapped, 2, -2)))
check("P55/hosts", True, And((route > 0) == Or(literal, And(Not(invalid), mapped)),
      Implies(And(Not(literal), invalid, mapped), route == -1),
      (route == -2) == Not(Or(literal, invalid, mapped))))

# A borrowed connection never becomes the dialer's responsibility.
borrowed, dial_ok, negotiated = Bools("borrowed dial_ok negotiated")
acquired = And(Not(borrowed), dial_ok)
closed_here = And(acquired, Not(negotiated))
handed_off = And(acquired, negotiated)
check("P56/ownership", True, And(If(acquired, 1, 0) ==
      If(closed_here, 1, 0) + If(handed_off, 1, 0), Implies(borrowed, Not(closed_here))))

# Trace durations use zero for a missing or reversed timestamp.
start_time, end_time, returned_at = Ints("start_time end_time returned_at")
stop = If(end_time == 0, returned_at, end_time)
elapsed = If(Or(start_time == 0, stop == 0, stop < start_time), 0, stop - start_time)
check("P61/elapsed", And(start_time >= 0, end_time >= 0, returned_at >= 0,
      end_time <= I63, returned_at <= I63), And(0 <= elapsed, elapsed <= I63,
      (elapsed > 0) == And(start_time > 0, stop > start_time)))
request_start = Int("request_start")
check("X50/intermediate", And(request_start == 0, 0 < start_time, start_time < stop, stop <= I63),
      If(request_start == 0, 0, elapsed) == elapsed, example=True)

# Content type tests may overlap. The JSON branch is evaluated first.
ct, = Strings("ct")
has_json, has_xml = Contains(ct, "json"), Contains(ct, "xml")
use_xml = And(Not(has_json), has_xml)
check("P63/format", True, Not(use_xml) == Or(has_json, Not(has_xml)))
check("X47/current", ct == "application/json+xml", Not(And(has_json, has_xml)), example=True)
old_ct, = Strings("old_ct")
old_xml = And(Not(Contains(old_ct, "json")), Contains(old_ct, "xml"))
check("X51/intermediate", And(ct == "application/xml", old_ct == "application/json"),
      use_xml == old_xml, example=True)

# The basic example requires both a successful request and a 2xx result.
req_err = Bool("req_err")
fetched = If(req_err, -1, If(Not(ok), -2, 0))
check("P64/fetch", And(code >= 100, code <= 999),
      And((fetched == 0) == And(Not(req_err), code / 100 == 2),
          Implies(And(req_err, Not(ok)), fetched == -1)))

# A failed save leaves the successful prefix unchanged and terminates the loop.
saved, file_count = Ints("saved file_count")
save_ok = Bool("save_ok")
prefix = If(save_ok, saved + 1, saved)
status = If(Not(save_ok), 400, If(prefix == file_count, 200, 0))
check("P67/save", And(0 <= saved, saved < file_count),
      And(saved <= prefix, prefix <= file_count, (status == 200) == (prefix == file_count),
          Implies(status == 400, prefix == saved), Implies(status == 0, prefix > saved)))
check("X48/current", And(0 <= saved, saved < file_count, status == 400), prefix == 0, example=True)
copy_domain = And(n >= 0, n <= total, Implies(copy_err == 0, n == total))
upload_status = If(copy_err != 0, 400, 200)
check("P68/upload", copy_domain, And(Implies(upload_status == 200, n == total),
      Implies(Or(n < total, copy_err != 0), upload_status == 400)))
check("X35/old", And(copy_domain, n < total), upload_status == 200, example=True)

# A failed write is terminal, including when a custom order delayed emission.
ordered_headers, field_error, later_error = Bools("ordered_headers field_error later_error")
first_failure = If(field_error, 1, If(later_error, 2, 0))
check("P28/write", True, And((first_failure == 0) == Not(Or(field_error, later_error)),
      Implies(And(field_error, later_error), first_failure == 1)))
check("X45/old", And(ordered_headers, field_error),
      Or(And(Not(ordered_headers), field_error), later_error), example=True)
present = Bool("present")
copied_by_add = And(present, size > 0)
check("X46/old", And(size >= 0, size <= I63), copied_by_add == present, example=True)

# The examples use the machine's signed int. Check both target widths.
for bits in (32, 64):
    capacity, cursor, end = BitVecs("capacity cursor end", bits)
    bounds = And(capacity >= 0, cursor >= 0, cursor < end)
    take = If(capacity < end - cursor, capacity, end - cursor)
    check(f"P68/slow-reader-{bits}", bounds, And(take >= 0, take <= capacity,
          cursor + take >= cursor, cursor + take <= end))
    old = If(cursor + capacity >= end, end - cursor, capacity)
    check(f"X36/old-{bits}", bounds, old <= end - cursor, example=True)

groups = {p for label in proofs for p in label.split("/")[0].split(",")}
missing = {f"P{i:02}" for i in range(1, 69)} - groups
if missing:
    raise RuntimeError(f"missing model checks: {sorted(missing)}")
print(f"{len(groups)} groups, {len(proofs)} proofs, {len(witnesses)} witnesses")
