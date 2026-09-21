-- Staff roles beyond admin: each sees only its own part of the admin panel (enforced per RPC in pkg/grpcmiddleware).
ALTER TYPE user_role ADD VALUE IF NOT EXISTS 'support';
ALTER TYPE user_role ADD VALUE IF NOT EXISTS 'finance';
ALTER TYPE user_role ADD VALUE IF NOT EXISTS 'city_ops';
ALTER TYPE payout_account_status ADD VALUE IF NOT EXISTS 'rejected';
