"""Get 8 recordings with their text for each of 14 languages from FLEURS: fleurs-clips.py FOLDER"""
import json,urllib.request,concurrent.futures as c,sys,tarfile,os
C=dict(ar='ar_eg',cs='cs_cz',de='de_de',en='en_us',es='es_419',fa='fa_ir',fr='fr_fr',hi='hi_in',it='it_it',ko='ko_kr',pt='pt_br',ru='ru_ru',uk='uk_ua',zh='cmn_hans_cn')
D=sys.argv[1]; os.makedirs(D,exist_ok=True); B='https://huggingface.co/datasets/google/fleurs/resolve/main/data/'
def one(k):
    t=urllib.request.urlopen(B+C[k]+'/test.tsv',timeout=20).read().decode()
    text={}
    for l in t.splitlines():
        f=l.split('\t'); text[f[1]]=(f[0],f[2],f[-1])
    out=[]; ids=set()
    with urllib.request.urlopen(B+C[k]+'/audio/test.tar.gz',timeout=20) as r, tarfile.open(fileobj=r,mode='r|gz') as tar:
        for m in tar:
            n=m.name.split('/')[-1]
            if not m.isfile() or n not in text or text[n][0] in ids: continue
            ids.add(text[n][0]); p=f'{D}/{k}{len(out)}.wav'
            open(p,'wb').write(tar.extractfile(m).read()); out.append((k,p,text[n][1],text[n][2]))
            if len(out)==8: return out
    return out
res=[]
with c.ThreadPoolExecutor(5) as ex:
    fs={k:ex.submit(one,k) for k in C}
    for k,f in fs.items():
        try: res+=f.result(timeout=50)
        except Exception as e: print(k,'failed',repr(e)[:150])
json.dump(res,open(D+'/list.json','w'),ensure_ascii=False); print(len(res),'clips')
