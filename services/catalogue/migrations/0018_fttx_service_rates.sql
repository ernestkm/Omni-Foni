-- FTTx joins the multi-service rating dimensions. Fixed-access IPDR is rated
-- per kilobyte against service_rates like mobile data; the recurring FTTx
-- line rental lives in fttx_rate_cards (0017).
ALTER TABLE service_rates DROP CONSTRAINT service_rates_service_type_check;
ALTER TABLE service_rates ADD CONSTRAINT service_rates_service_type_check
    CHECK (service_type IN ('voice', 'sms', 'data', 'vas', 'fttx'));

ALTER TABLE product_offerings DROP CONSTRAINT product_offerings_service_type_check;
ALTER TABLE product_offerings ADD CONSTRAINT product_offerings_service_type_check
    CHECK (service_type IN ('voice', 'sms', 'data', 'vas', 'fttx'));
