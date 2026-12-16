/* eslint-disable @typescript-eslint/restrict-template-expressions */
/* eslint-disable unicorn/max-nested-calls */
import { createLogger, format, transports } from 'winston';

export const logger = createLogger({
  level: 'info',
  format: format.json(),
  transports: [
    // eslint-disable-next-line @typescript-eslint/no-unsafe-class-instance-assignment
    new transports.Console({
      format: format.combine(
        format.colorize(),
        format.timestamp(),
        format.splat(),
        format.printf(({ level, message, timestamp }) => `${timestamp} ${level}: ${message}`),
      ),
    }),
  ],
});
