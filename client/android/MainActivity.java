package app.warpendpoint.studio;

import android.app.Activity;
import android.os.Bundle;
import android.content.Intent;
import android.net.Uri;
import android.net.ConnectivityManager;
import android.net.LinkProperties;
import android.webkit.*;
import android.widget.*;
import java.io.*;
import java.net.InetAddress;
import java.nio.charset.StandardCharsets;

public final class MainActivity extends Activity {
    private WebView web;
    private Process engine;
    private boolean closed;
    private Uri origin;
    private ValueCallback<Uri[]> picker;
    private String pendingExport;
    private static final int IMPORT = 11, EXPORT = 12;

    @Override public void onCreate(Bundle state) {
        super.onCreate(state);
        getWindow().setStatusBarColor(0xff59627a);
        web = new WebView(this);
        setContentView(web);
        web.setBackgroundColor(0xffe2e7ee);
        web.getSettings().setJavaScriptEnabled(true);
        web.getSettings().setDomStorageEnabled(true);
        web.getSettings().setAllowFileAccess(false);
        web.getSettings().setAllowContentAccess(false);
        web.addJavascriptInterface(new FilesBridge(), "PlatformFiles");
        web.setWebViewClient(new WebViewClient() {
            @Override public boolean shouldOverrideUrlLoading(WebView view, WebResourceRequest req) {
                Uri uri = req.getUrl();
                if (origin != null && "http".equals(uri.getScheme()) && "127.0.0.1".equals(uri.getHost()) && uri.getPort()==origin.getPort()) return false;
                if (req.isForMainFrame() && "https".equals(uri.getScheme())) {
                    try { startActivity(new Intent(Intent.ACTION_VIEW,uri)); } catch (RuntimeException e) { toast("没有可打开网页的应用"); }
                }
                return true;
            }
        });
        web.setWebChromeClient(new WebChromeClient() {
            @Override public boolean onShowFileChooser(WebView w, ValueCallback<Uri[]> cb, FileChooserParams params) {
                if (picker!=null) picker.onReceiveValue(null);
                picker=cb;
                Intent intent=new Intent(Intent.ACTION_OPEN_DOCUMENT).addCategory(Intent.CATEGORY_OPENABLE).setType("*/*");
                try { startActivityForResult(intent,IMPORT); } catch (RuntimeException e) { picker=null;cb.onReceiveValue(null); }
                return true;
            }
        });
        new Thread(this::startEngine,"warp-engine").start();
    }
    private void startEngine() {
        try {
            String lib=getApplicationInfo().nativeLibraryDir;
            ProcessBuilder builder=new ProcessBuilder(lib+"/libstudio.so");
            builder.environment().put("CFST_BIN",lib+"/libcfst.so");
            builder.environment().put("WARP_LISTEN","127.0.0.1:0");
            builder.environment().put("WARP_DATA_DIR",getFilesDir().getAbsolutePath());
            builder.environment().put("TMPDIR",getCacheDir().getAbsolutePath());
            ConnectivityManager mgr=(ConnectivityManager)getSystemService(CONNECTIVITY_SERVICE);
            LinkProperties props=mgr.getLinkProperties(mgr.getActiveNetwork());
            if(props!=null){
                StringBuilder servers=new StringBuilder();
                for(InetAddress addr:props.getDnsServers()) servers.append(addr.getHostAddress()).append(' ');
                builder.environment().put("WARP_ANDROID_DNS",servers.toString().trim());
            }
            builder.redirectErrorStream(true);
            Process process;
            synchronized(this) {
                if(closed) return;
                engine=process=builder.start();
            }
            try(BufferedReader in=new BufferedReader(new InputStreamReader(process.getInputStream(),StandardCharsets.UTF_8))){
                String first=in.readLine();
                if(first==null||!first.startsWith("http://127.0.0.1:")) throw new IOException("本机测速服务启动失败");
                runOnUiThread(()->{if(!closed){origin=Uri.parse(first);web.loadUrl(first);}});
                while(in.readLine()!=null) { /* drain without logging private URLs or device data */ }
            }
            process.waitFor();
            runOnUiThread(()->{if(!closed) toast("本机服务已退出，请重新打开应用");});
        } catch(Exception e) {
            runOnUiThread(()->{if(!closed){TextView error=new TextView(this);error.setText("启动测速服务失败\n"+e.getMessage());setContentView(error);}});
        }
    }
    public final class FilesBridge {
        @JavascriptInterface public void save(String name,String contents) {
            if (!"warp-nodes.yaml".equals(name) && !"cdn-ranking.csv".equals(name)) return;
            runOnUiThread(()->{
                if(closed||pendingExport!=null)return;
                pendingExport=contents;
                Intent intent=new Intent(Intent.ACTION_CREATE_DOCUMENT).addCategory(Intent.CATEGORY_OPENABLE)
                    .setType(name.endsWith(".csv")?"text/csv":"text/yaml").putExtra(Intent.EXTRA_TITLE,name);
                try{startActivityForResult(intent,EXPORT);}catch(RuntimeException e){pendingExport=null;toast("无法打开文件选择器");}
            });
        }
    }
    @Override protected void onActivityResult(int request,int result,Intent data){
        super.onActivityResult(request,result,data);
        Uri file=result==RESULT_OK&&data!=null?data.getData():null;
        if(request==IMPORT&&picker!=null){picker.onReceiveValue(file==null?null:new Uri[]{file});picker=null;}
        if(request==EXPORT){
            String text=pendingExport;pendingExport=null;
            if(file!=null&&text!=null)try(OutputStream out=getContentResolver().openOutputStream(file,"wt")){
                if(out==null) throw new IOException();out.write(text.getBytes(StandardCharsets.UTF_8));toast("已保存");
            }catch(IOException e){toast("写入文件失败");}
        }
    }
    private void toast(String msg){Toast.makeText(this,msg,Toast.LENGTH_LONG).show();}
    @Override public void onDestroy(){
        synchronized(this){closed=true;if(engine!=null)engine.destroy();}
        if(picker!=null){picker.onReceiveValue(null);picker=null;}
        web.removeJavascriptInterface("PlatformFiles");web.destroy();super.onDestroy();
    }
}
