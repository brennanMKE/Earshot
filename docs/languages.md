# Languages

`GET /v1/info` lists every language that the model accepts, which is about 100.
These 14 are the ones that [Mouthpiece](https://github.com/brennanMKE/Mouthpiece)
also speaks. Each was tested with 8 recordings of people who read a sentence, from
the test part of [FLEURS](https://huggingface.co/datasets/google/fleurs) (CC BY 4.0),
on an M4 Pro on 2026-12-24.

| Code | Language | Detected | Characters wrong |
|---|---|---|---|
| ar | Arabic | 8 of 8 | 4.2% |
| cs | Czech | 8 of 8 | 5.3% |
| de | German | 8 of 8 | 0.3% |
| en | English | 8 of 8 | 2.5% |
| es | Spanish | 8 of 8 | 0.3% |
| fa | Persian | 8 of 8 | 7.1% |
| fr | French | 8 of 8 | 6.3% |
| hi | Hindi | 7 of 8 | 10.0% |
| it | Italian | 8 of 8 | 0.6% |
| ko | Korean | 8 of 8 | 4.6% |
| pt | Portuguese | 8 of 8 | 2.3% |
| ru | Russian | 8 of 8 | 0.4% |
| uk | Ukrainian | 8 of 8 | 1.4% |
| zh | Chinese | 8 of 8 | 7.0% |

- Eight clips are few: this finds a language that does not work, and does not rank
  those that do. A number written as a word counts as wrong too.
- One Hindi clip was detected as Urdu. The two sound alike and are written
  differently, so give `language` when you know it. The count for that clip is
  with the language given.
- A clip of 9 to 15 seconds took about 1.1 s. Hindi was measured again
  after a fix, and takes 0.7 to 1.7 s.
- The clips are clear speech of one person. Noise, short answers and phone
  microphones were not tested.

`scripts/fleurs-clips.py FOLDER` gets the same clips and their text.
