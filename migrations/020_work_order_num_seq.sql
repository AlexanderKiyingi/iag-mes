-- Work-order numbers from a sequence.
--
-- WO numbers used to be MAX(existing)+1, read in one statement and inserted
-- in another with no lock. Two work orders raised at the same moment read the
-- same MAX and both tried to take the same number; the second insert failed
-- on the UNIQUE(num) constraint and the person saw an error. nextval() hands
-- each caller its own number, whatever the timing.
--
-- The format stays WO-<n> (no padding), and numbering carries on from the
-- highest WO number in use, or from 2280 (so the first is WO-2281) when there
-- are none, exactly as before. Numbers are never reused.

CREATE SEQUENCE IF NOT EXISTS mes_work_order_num_seq;

-- Move the counter up to the highest number in use, never down: a re-run, or
-- numbers already handed out, must not be issued twice. {1,18} keeps the cast
-- inside bigint even if someone typed an absurd number by hand.
SELECT setval('mes_work_order_num_seq', m)
FROM (SELECT GREATEST(
          COALESCE(MAX(substring(num FROM 4)::bigint) FILTER (WHERE num ~ '^WO-[0-9]{1,18}$'), 0),
          2280) AS m
      FROM mes_work_orders) x
WHERE m > (SELECT CASE WHEN is_called THEN last_value ELSE 0 END FROM mes_work_order_num_seq);
