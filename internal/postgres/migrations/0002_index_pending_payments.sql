-- Pending payments are few, so this index stays small however many payments exist.
CREATE INDEX payments_pending_created_at ON payments (created_at) WHERE status = 'pending';
