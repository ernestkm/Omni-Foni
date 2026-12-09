-- Expand the scheduler's generated CHECK constraints for QoS reports.
-- 0001_init.sql is immutable; only the two named constraints are replaced.
ALTER TABLE schedules DROP CONSTRAINT IF EXISTS schedules_report_kind_check;
ALTER TABLE schedules ADD CONSTRAINT schedules_report_kind_check
  CHECK (report_kind IN ('cdrs','summary','payments','charges','low_balance','qos'));

ALTER TABLE schedules DROP CONSTRAINT IF EXISTS schedules_group_by_check;
ALTER TABLE schedules ADD CONSTRAINT schedules_group_by_check
  CHECK (group_by IN ('none','prefix','day','destination','account','trunk'));
