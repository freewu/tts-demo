import streamlit as st

st.sidebar.success("Select a demo above.")

intro_page = st.Page("pages/intro.py", title="TTS Demo Introduction")

xtts_page = st.Page("pages/XTTS/xtts_demo.py", title="XTTS Demo")
your_tts_page = st.Page("pages/YourTTS/yourtts_demo.py", title="YourTTS Demo")

pg = st.navigation([intro_page, xtts_page, your_tts_page])
st.set_page_config(page_title="TTS Demo", page_icon="📈")
pg.run()