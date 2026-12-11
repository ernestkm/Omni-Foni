-- Paystack joins the supported gateway set.
ALTER TABLE payments DROP CONSTRAINT IF EXISTS payments_gateway_check;
ALTER TABLE payments ADD CONSTRAINT payments_gateway_check
    CHECK (gateway IN ('stripe', 'payfast', 'paypal', 'paystack'));
