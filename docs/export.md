# CSV export

The **Export** page downloads VitaWatt history as a CSV file. Choose a date range and one of three data types:

- **Detailed samples** within the retention window (currently limited to 31 days per export). Each row is one timestamp, source, origin, metric, value, and unit.
- **Hourly summaries** for any period, with production, consumption, battery charge and discharge, grid import, SOC minimum and maximum, grid outage seconds, sample count, and gaps.
- **Daily summaries** with the same columns, one row per local day.

Dates use the instance time zone. Files start with a UTF-8 byte order mark, use a dot decimal separator, and include a localized header row followed by a stable technical column-ID row, so they open cleanly in Excel and LibreOffice.

## Row order

CSV files always keep **ascending chronological order, oldest rows first**. This is deliberate: analysis tools, spreadsheets, and scripts can read the file sequentially without reversing it. The tables on the web pages show the newest rows first for quick reading, but the exported file does not follow that display order.
