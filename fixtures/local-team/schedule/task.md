# Maintenance schedule

Read inputs/slots.tsv. Choose the earliest slot with at least 30 minutes of duration and no booking (booking must be free). Create answer.txt with the exact line "Selected: " followed by the start time, then a second line "Minutes: " followed by the slot duration. The tester should check that the chosen start is the earliest eligible one and the duration is correct. The integrator should preserve answer.txt and name it in the final reply.
